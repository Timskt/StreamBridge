'use strict';

function renderProfiles(parent) {
  const presets = [
    ['极简', 64, 1, 1], ['节能', 128, 2, 1], ['均衡', 256, 4, 2], ['高性能', 0, 0, 0]
  ];
  const choose = element('select');
  choose.setAttribute('aria-label', '资源模式');
  choose.add(new Option('自定义', ''));
  for (const [name, memory, cpu, workers] of presets) {
    const layout = memory ? memory + ' MiB · 并行度 ' + cpu + (filterEnabled ? ' · 编码 ' + workers : '') : '使用系统默认值';
    choose.add(new Option(name + ' · ' + layout, name));
  }
  const apply = button('填入建议值', () => {
    const entry = presets.find(([name]) => name === choose.value);
    if (!entry) return;
    config.memory_limit_mib = entry[1];
    config.max_procs = entry[2];
    if (filterEnabled) config.filter_max_workers = entry[3];
    changed();
    render();
    message('资源参数已填入。请核对并保存，重启后生效。');
    page.querySelector('[data-field=memory_limit_mib]')?.focus();
  });
  apply.disabled = true;
  choose.onchange = () => { apply.disabled = !choose.value; };
  const grid = panel('资源模式', '选择一组运行参数，再根据实际画幅、码率和并发量调整。FFmpeg 子进程单独占用内存。', null, parent);
  grid.append(row(choose, apply));
  grid.classList.add('profile');
}

async function renderHistory() {
  page.append(element('h1', '', '配置历史'));
  const list = panel('保存前的版本', '最多保留 8 份、合计 4 MiB。历史在本地加密保存，网关重启后仍可恢复。恢复会写入磁盘，开启自动加载时网关会尝试应用。');
  try {
    const data = await request('history');
    if (!list.isConnected) return;
    if (data.revision !== revision) return message('磁盘版本已变化，请重新加载配置。', 'error');
    if (!data.entries.length) list.append(element('p', 'description', '当前没有可恢复的保存前版本。'));
    for (const item of data.entries) {
      const detail = element('details', 'wide history-entry');
      const date = new Date(item.saved).toLocaleString('zh-CN', {hour12: false});
      const effect = item.diff.requires_standard ? '运行需 Standard' : item.diff.restart ? '需要重启' : '可热更新';
      detail.append(element('summary', '', date + ' · ' + effect));
      const fields = item.diff.changes.map(change => change.path);
      detail.append(element('p', 'description', fields.length ? fields.join('、') : '配置字段一致，原始文件内容不同。'));
      if (item.issue) detail.append(element('p', 'description', item.issue));
      const restore = button('恢复此版本', async () => {
        if (!await confirmAction('恢复历史配置', '恢复到 ' + date + ' 保存前的配置并放弃未保存的编辑？', '恢复')) return;
        $('workspace').inert = true;
        try {
          const result = await request('restore', undefined, {revision, restore: item.revision});
          sourceIndex = filterIndex = targetIndex = outputIndex = srtOutputIndex = whipOutputIndex = 0;
          sceneIndex = -1;
          loadConfig(result);
          if (result.requires_standard) return message('已恢复磁盘配置。' + standardTemplateHint);
          const followUp = result.restart_required ? '请重启网关。' : result.application === 'pending' ? '可点击「应用配置」。' : '';
          message('已恢复磁盘配置。' + followUp);
        } catch (error) {
          if (error.status === 401) return lock('请重新登录。');
          message(error.message, 'error');
        } finally {
          $('workspace').inert = false;
        }
      });
      restore.disabled = !item.diff.valid;
      detail.append(restore);
      const rollback = button('回滚并应用', async () => {
        if (!await confirmAction('回滚运行配置', '回滚到 ' + date + ' 的配置并立即尝试应用？当前运行状态可能需要重启。', '回滚并应用')) return;
        $('workspace').inert = true;
        try {
          const result = await request('rollback', undefined, {revision, restore: item.revision});
          sourceIndex = filterIndex = targetIndex = outputIndex = srtOutputIndex = whipOutputIndex = 0;
          sceneIndex = -1;
          loadConfig(result);
          if (result.requires_standard) return message('已回滚磁盘配置。' + standardTemplateHint);
          const state = result.applied ? '配置已原子回滚并应用。' :
            result.restart_required ? '配置已原子回滚到磁盘，需重启网关后生效。' : '配置已原子回滚到磁盘。';
          message(state);
        } catch (error) {
          if (error.status === 401) return lock('请重新登录。');
          message(error.message, 'error');
        } finally {
          $('workspace').inert = false;
        }
      }, 'quiet');
      rollback.disabled = !item.diff.valid;
      detail.append(rollback);
      list.append(detail);
    }
  } catch (error) {
    if (error.status === 401) return lock('请重新登录。');
    if (list.isConnected) message(error.message, 'error');
  }
}

const callStages = {invite: '收到邀请', sdp: '解析 SDP', waiting_ack: '等待 ACK', connecting: '连接媒体端',
  waiting_keyframe: '等待关键帧', waiting_video: '等待视频', first_video: '当前分支首帧', streaming: '已写出多帧',
  recovering: '等待恢复', closed: '已结束', rejected: '已拒绝'};
const callReasons = {ack_timeout: 'ACK 超时', tcp_timeout: 'TCP 写超时', bye: '平台结束', peer_closed: '接收端断开',
  playback_paused: '已暂停点播', target_disabled: '平台已停用',
  conflicting_channel: '点播通道标识冲突', oversized: 'INVITE 报文过大',
  reload_media_capacity: '切换后订阅名额不足', reload_channel_removed: '通道已移除', reload_viewer_changed: '独立点播来源已变更',
  stopped: '本机停止', tcp_dial: 'TCP 连接失败', tcp_read: 'TCP 读取失败', rtp_write: 'RTP 写入失败',
  tcp_dial_bind: '媒体出口地址不可用', tcp_dial_route: '媒体地址不可达', tcp_dial_timeout: 'TCP 连接超时',
  tcp_dial_refused: '媒体服务器拒绝连接',
  media_ip: '未授权媒体地址', cancelled: '平台取消', pending: '重复邀请', identity: '身份无效', sdp: 'SDP 格式错误',
  unknown_dialog: '未知对话', response_failed: '应答失败', rtp_unavailable: '无法分配 RTP', unmatched: '未匹配平台'};

const mediaWindowClock = new Intl.DateTimeFormat('zh-CN', {
  hour: '2-digit', minute: '2-digit', second: '2-digit', fractionalSecondDigits: 3, hourCycle: 'h23'
});

function mediaWindowPeriod(window) {
  return mediaWindowClock.format(new Date(window.start)) + ' – ' + mediaWindowClock.format(new Date(window.end)) +
    ' · ' + (window.elapsed_ms / 1000).toFixed(3) + ' 秒';
}

function mediaWindowRate(frames, window) {
  return frames == null || !window?.elapsed_ms ? '暂无采样' : (1000 * frames / window.elapsed_ms).toFixed(1) + ' fps';
}

function mediaWindowFrames(frames) {
  return frames == null ? '暂无采样' : frames + ' 帧';
}

function mediaWindowIndex(window) {
  const key = (source, filter, channel) => JSON.stringify([source, filter || '', channel || '']);
  const inputs = new Map((window?.inputs || []).map(input => [input.source, input]));
  const encoders = new Map((window?.encoding || []).map(row => [key(row.source, row.filter, row.channel), row]));
  const playbacks = new Map((window?.playbacks || []).map(row => [row.id, row]));
  return {window, inputs, encoders, playbacks, key};
}

// GB can serve a virtual channel via a parent Catalog entry or a separate
// source#channel registration. Both use the parent's input and one encoder.
function playbackBranch(call, index) {
  const [source, channel] = (call.source || '').split('#');
  const output = index.playbacks.get(call.id);
  return {source, channel: channel || output?.channel, filter: output?.filter};
}

function mediaWindowPanel(call, index, branch = playbackBranch(call, index)) {
  const {window, inputs, encoders, playbacks, key} = index;
  const panel = element('section', 'media-window');
  panel.append(element('h3', '', '同一时段的帧率与队列'));
  const output = call && playbacks.get(call.id);
  if (!window || (call && !output)) {
    panel.append(element('p', 'description', call ? '等待本次点播的相邻采样。' : '等待网关的相邻采样。'));
    return panel;
  }
  panel.append(element('p', 'media-window-time', mediaWindowPeriod(window)));
  const stages = element('div', 'media-window-stages');
  function stage(kind, title, frames, rows) {
    const item = element('section', 'media-window-stage');
    item.dataset.stage = kind;
    item.append(element('h4', '', title), element('strong', 'media-window-rate', mediaWindowRate(frames, window)));
    const table = element('dl', 'media-window-values');
    for (const [label, value] of rows) table.append(element('dt', '', label), element('dd', '', value));
    item.append(table);
    stages.append(item);
  }
  const input = inputs.get(branch.source);
  stage('input', '来源', input?.frames, [
    ['输入帧数', mediaWindowFrames(input?.frames)],
    ['PS · 排队', mediaWindowFrames(input?.ps_queue?.queued)],
    ['PS · 丢弃视频', mediaWindowFrames(input?.ps_queue?.discarded_video)],
    ['AU · 排队', mediaWindowFrames(input?.au_queue?.queued)],
    ['AU · 丢弃视频', mediaWindowFrames(input?.au_queue?.discarded_video)]
  ]);
  if (branch.filter || branch.channel) {
    const encoding = encoders.get(key(branch.source, branch.filter, branch.channel));
    stage('encoding', (branch.channel ? '虚拟通道' : '共享编码') + ' · ' + (branch.channel || branch.filter), encoding?.output_frames, [
      ['送编码', mediaWindowFrames(encoding?.input_frames) + ' · ' + mediaWindowRate(encoding?.input_frames, window)],
      ['编码产出', mediaWindowFrames(encoding?.output_frames)],
      ['自适应跳帧', mediaWindowFrames(encoding?.skipped_frames)],
      ['排队', mediaWindowFrames(encoding?.queue?.queued)],
      ['丢弃视频', mediaWindowFrames(encoding?.queue?.discarded_video)]
    ]);
  }
  if (output) {
    const rows = [['完整写出', mediaWindowFrames(output.written_frames)],
      ['排队', mediaWindowFrames(output.queue?.queued)], ['丢弃视频', mediaWindowFrames(output.queue?.discarded_video)]];
    if (call.transport === 'tcp') {
      rows.push(['已结束慢写（≥ 100 ms）', output.slow_writes == null ? '暂无采样' : output.slow_writes + ' 次']);
      if (call.tcp_write_ms > 0) rows.push([output.previous_write ? '仍在写旧分支' : '仍在写入', call.tcp_write_ms + ' ms']);
    }
    stage('output', 'GB 本机写出', output.written_frames, rows);
  }
  panel.append(stages, element('p', 'description', '排队数取时段结束时的值，来源队列汇总所有订阅者。丢弃数仅计本时段。接收与解码请在平台侧核实。'));
  return panel;
}

function playbackKey(call) {
  return 'call:' + call.id + ':' + call.started_unix_ms;
}

// Only expanded calls with a manual reading have state. Refreshing the list
// attaches their last reading to the new row without querying another socket.
const playbackSamples = new Map();

function stopPlaybackSamples() {
  for (const {controller, panel} of playbackSamples.values()) {
    controller?.abort();
    // A hidden tab may still show the old DOM if the next status fetch fails.
    if (panel.isConnected) drawTCPReading({panel});
  }
  playbackSamples.clear();
}

function dropPlaybackSample(key) {
  playbackSamples.get(key)?.controller?.abort();
  playbackSamples.delete(key);
}

function showPlaybacks(result) {
  const root = $('live');
  const opened = new Set([...root.querySelectorAll('.call[open]')].map(node => node.dataset.playback));
  const requested = root.dataset.playback;
  delete root.dataset.playback;
  const calls = result.playbacks || [];
  const media = mediaWindowIndex(result.media_window);
  const block = element('section', 'panel call-list');
  block.append(element('h2', '', '最近点播'), element('p', 'description', '按 INVITE 时间倒序，最多 64 次。各阶段标注距邀请的毫秒数。接收端解码状态需在平台侧核实。'));
  if (requested && !calls.some(call => playbackKey(call) === requested)) {
    block.append(element('p', 'hint', '所选点播已离开最近记录。'));
  } else if (!calls.length) block.append(element('p', 'hint', '等待平台下发 INVITE。'));
  let destination;
  const firstView = !root.querySelector('.call');
  for (const [index, call] of calls.entries()) {
    const detail = element('details', 'call');
    detail.dataset.call = String(call.id);
    detail.dataset.playback = playbackKey(call);
    detail.open = requested ? requested === detail.dataset.playback : opened.has(detail.dataset.playback) || index === 0 && firstView;
    const summary = element('summary');
    if (requested === detail.dataset.playback) destination = summary;
    const time = new Date(call.started_unix_ms).toLocaleString('zh-CN', {hour12: false});
    const active = call.closed_ms == null && !['closed', 'rejected'].includes(call.stage);
    const videoAge = active && call.video_frames && call.video_gap_ms != null ? call.video_gap_ms : null;
    const stage = videoAge != null && ['streaming', 'first_video'].includes(call.stage)
      ? (call.stage === 'first_video' ? callStages.first_video : '最近视频') + ' · ' + videoAge + ' ms 前'
      : callStages[call.stage] || call.stage;
    const reason = callReasons[call.reason] || call.reason;
    summary.append(element('span', 'call-id', '点播 ' + call.id), element('small', '', time));
    const route = [call.source, call.target, call.transport?.toUpperCase()].filter(Boolean).join(' · ');
    if (route) summary.append(element('span', 'call-route', route));
    const failed = call.stage === 'rejected' || call.reason?.includes('timeout') || call.reason?.startsWith('tcp_dial');
    summary.append(element('strong', failed ? 'danger' : '', [stage, reason].filter(Boolean).join(' · ')));
    detail.append(summary);
    // Populate expanded rows before restoring their nested queue state and focus.
    if (detail.open) renderCallDetail(detail, call, active, videoAge, media);
    detail.ontoggle = () => {
      if (!detail.isConnected) return;
      if (!detail.open) {
        dropPlaybackSample(detail.dataset.playback);
        detail.replaceChildren(summary);
      } else if (detail.childElementCount === 1) renderCallDetail(detail, call, active, videoAge, media);
    };
    block.append(detail);
  }
  updateMonitor([block]);
  for (const [key, entry] of playbackSamples) {
    if (!entry.panel.isConnected) dropPlaybackSample(key);
  }
  if (destination) {
    destination.focus({preventScroll: true});
    destination.scrollIntoView({block: 'center'});
  }
}

function renderCallDetail(detail, call, active, videoAge, media) {
  const steps = [['INVITE', 0], ['SDP', call.sdp_ms], ['应答 ' + (call.sip_status || ''), call.answer_ms], ['ACK', call.ack_ms],
    ['TCP 连接', call.connected_ms], ['等待关键帧', call.wait_keyframe_ms], ['关键帧', call.keyframe_ms],
    ['首帧写出', call.first_video_ms], ['第二帧', call.second_video_ms], ['最新帧', call.last_video_ms], ['回收', call.closed_ms]];
  const line = element('ol', 'call-line');
  for (const [name, ms] of steps.filter(([, t]) => t != null).sort((a,b) => a[1] - b[1])) {
    const phase = element('li');
    phase.append(element('span', '', name), element('small', '', '+' + ms + ' ms'));
    line.append(phase);
  }
  const stats = element('div', 'stats');
  if (call.contact_mode) {
    const contacts = {register: '注册映射', keepalive: '心跳映射', configured: '配置地址'};
    stats.append(metric('Contact', contacts[call.contact_mode] || '未知'),
      metric('应答回程', call.response_route === 'source' ? '请求源端口' : 'Via 指定端口'),
      metric('200 重发', call.response_retries || 0));
  }
  if (call.reason === 'ack_timeout') {
    const hint = call.ack_datagrams
      ? '等待期间监听端口收到 ' + call.ack_datagrams + ' 个 ACK，均未确认本次点播。核对来源、双方标签和 CSeq，并排除其他并发呼叫。'
      : '等待期间监听端口未收到 ACK。请核对平台收到的 200 应答、Contact 地址及网络回程。';
    detail.append(element('p', 'hint', hint));
  }
  stats.append(metric('视频帧', call.video_frames), metric('最长帧间隔', call.video_frames > 1 ? call.max_video_gap_ms + ' ms' : '—', '相邻两帧均写完后统计。当前等待单独显示。'),
    metric('排队峰值', call.queue_peak_frames + ' 帧'), metric('恢复次数', call.recoveries));
  if (videoAge != null) stats.append(metric('距视频写出', videoAge + ' ms'));
  if (active && call.audio_packets && call.audio_gap_ms != null) stats.append(metric('距音频写出', call.audio_gap_ms + ' ms'));
  if (active && call.tcp_write_ms > 0) stats.append(metric('本次 TCP 写入已用', call.tcp_write_ms + ' ms'));
  if (call.transport === 'tcp') stats.append(metric('最长写入', call.max_tcp_write_ms + ' ms'), metric('慢写次数', call.tcp_slow_writes));
  if (call.video_frames) stats.append(metric('RTP PTS 低 32 位（90 kHz）', call.video_pts_90k ?? '—', 'RTP 时间戳在线路上只保留低 32 位，约每 13 小时 15 分 22 秒回绕。'),
    metric('DTS 低 32 位（90 kHz）', call.video_dts_90k ?? '—', '此对话诊断记录中的解码时间戳只保留低 32 位，约每 13 小时 15 分 22 秒回绕。'),
    metric('PTS 重排', call.reordered_pts || 0), metric('DTS 回退', call.dts_regressions || 0));
  if (call.audio_packets) stats.append(metric('音频包', call.audio_packets), metric('音频 − 视频 PTS', (call.audio_lead_ms || 0) + ' ms'));
  detail.append(line, stats);
  if (active) detail.append(mediaWindowPanel(call, media));
  if (active && !monitorRole && call.transport === 'tcp' && call.connected_ms != null) detail.append(tcpSamplePanel(call));
  if (call.tcp_failure) detail.append(tcpFailurePanel(call.tcp_failure));
  const timing = call.video_timing;
  if (timing?.samples) {
    const latency = element('section', 'call-latency');
    latency.append(element('h3', '', '网关处理耗时'));
    const peaks = element('div', 'stats');
    peaks.append(metric('接收至 PS 峰值', timing.max_processing_ms + ' ms'),
      metric('PS 至写入前峰值', timing.max_queue_ms + ' ms'),
      metric('接收至写完峰值', timing.max_total_ms + ' ms'), metric('采样帧数', timing.samples));
    latency.append(peaks);
    if (timing.gap_at_ms) {
      latency.append(element('p', 'description', '最长间隔后的帧在邀请后 ' + timing.gap_at_ms + ' ms 写完。该帧处理 ' +
        timing.gap_processing_ms + ' ms，排队 ' + timing.gap_queue_ms + ' ms，写入 ' + timing.gap_write_ms + ' ms。'));
    }
    detail.append(latency);
  }
  const queues = queueDetails([['当前点播', call.queue]]);
  if (queues) detail.append(queues);
}

function tcpSamplePanel(call) {
  const key = playbackKey(call);
  const panel = element('section', 'tcp-sample');
  const action = button('查看 TCP 状态', async () => {
    if (playbackSamples.get(key)?.controller || !panel.isConnected) return;
    const controller = new AbortController();
    const entry = {panel, controller, reading:null};
    const timeout = setTimeout(() => {
      controller.abort();
      entry.controller = null;
      drawTCPReading(entry);
    }, 5000);
    controller.signal.addEventListener('abort', () => clearTimeout(timeout), {once:true});
    playbackSamples.set(key, entry);
    drawTCPReading(entry);
    try {
      const query = new URLSearchParams({playback_id: call.id, started_unix_ms: call.started_unix_ms});
      const result = await request('gb/tcp?' + query, controller.signal);
      if (result?.playback_id === call.id && result.started_unix_ms === call.started_unix_ms) entry.reading = result;
    } catch (error) {
      if (controller.signal.aborted) return;
      if (error.status === 401) return lock('编辑码已失效，请重新登录。');
    } finally {
      clearTimeout(timeout);
    }
    if (controller.signal.aborted) return;
    entry.controller = null;
    drawTCPReading(entry);
  });
  action.dataset.node = 'tcp-sample';
  const status = element('span', 'description', '按需读取本机发送情况');
  status.setAttribute('role', 'status');
  panel.append(row(status, action), element('div'));
  const entry = playbackSamples.get(key);
  if (entry) {
    entry.panel = panel;
    drawTCPReading(entry);
  }
  return panel;
}

function drawTCPReading({panel, controller, reading}) {
  const action = panel.querySelector('button');
  const status = panel.querySelector('[role=status]');
  const body = panel.lastElementChild;
  body.replaceChildren();
  action.setAttribute('aria-disabled', String(Boolean(controller)));
  if (reading === undefined) {
    action.textContent = '查看 TCP 状态';
    status.textContent = '按需读取本机发送情况';
    return;
  }
  action.textContent = controller ? '采样中…' : '刷新 TCP 状态';
  if (controller) {
    status.textContent = '正在读取本机发送情况';
    return;
  }
  const tcp = reading?.socket;
  if (reading?.state !== 'sampled' || !tcp) {
    const messages = {inactive: '连接已失效，请刷新点播记录。', busy: '采样繁忙，请稍后重试。',
      unavailable: '当前系统暂时无法提供 TCP 数据。'};
    status.textContent = messages[reading?.state] || '读取失败，请重试。';
    return;
  }
  status.textContent = '本机采样 · ' + new Date(reading.sampled_unix_ms).toLocaleString('zh-CN', {hour12: false});
  const stats = element('div', 'stats');
  appendTCPMetrics(stats, tcp);
  const hint = tcp.send_window_bytes === 0 ? '对端接收窗口为零，请核对平台读取速度。'
    : tcp.unsent_bytes > 0 ? '待发送数据仍在本机网络缓冲区。'
    : '同一连接在 2 秒内复用采样。';
  body.append(stats, element('p', 'description', hint));
}

function appendTCPMetrics(stats, tcp) {
  if (tcp.unsent_bytes != null) stats.append(metric('待发送', tcp.unsent_bytes + ' 字节', '本机 TCP 仍在等待发送的数据量。'));
  if (tcp.unacked_segments != null) stats.append(metric('未确认段', tcp.unacked_segments));
  if (tcp.bytes_in_flight != null) stats.append(metric('在途数据', tcp.bytes_in_flight + ' 字节', '已发出、尚未收到确认的数据量。'));
  if (tcp.send_window_bytes != null) stats.append(metric('对端接收窗口', tcp.send_window_bytes + ' 字节'));
  stats.append(metric('往返时延', (tcp.rtt_us / 1000).toFixed(2) + ' ms'),
    metric('连接累计重传', tcp.retransmitted_bytes + ' 字节'));
  if (tcp.send_mss_bytes != null) stats.append(metric('发送 MSS', tcp.send_mss_bytes + ' 字节', '单个 TCP 段的最大数据长度。'));
  if (tcp.congestion_window_bytes != null) stats.append(metric('发送拥塞窗口', tcp.congestion_window_bytes + ' 字节', '本机拥塞控制在采样时允许的在途数据量。'));
  if (tcp.timeouts != null) stats.append(metric('连接累计超时次数', tcp.timeouts, 'Windows TCP 超时事件计数。'));
  if (tcp.backoff != null) stats.append(metric('重传退避指数', tcp.backoff, 'Linux TCP 当前重传定时器退避级别。'));
}

function tcpFailurePanel(failure) {
  const panel = element('section', 'call-latency');
  const frame = failure.keyframe ? '关键帧' : failure.video ? '视频帧' : '音频包';
  const progress = failure.written_bytes + ' / ' + failure.frame_bytes + ' 字节';
  panel.append(element('h3', '', frame + '写入失败'));
  const stats = element('div', 'stats');
  stats.append(metric('本帧 TCP 写入进度', progress, '包含 RTP 头和长度前缀。写入量来自本机套接字。'));
  const tcp = failure.socket;
  if (tcp) appendTCPMetrics(stats, tcp);
  const hint = tcp?.send_window_bytes === 0
    ? '采样时对端接收窗口为零。请核对平台读取速度和接收缓冲。'
    : tcp?.send_window_bytes > 0 && tcp.retransmitted_bytes > 0
      ? '采样时接收窗口仍开放，连接曾发生重传。请对照两端 TCP 确认进度和平台读取记录。'
      : '请核对链路丢包、重传与平台读取情况。';
  panel.append(stats, element('p', 'description', hint + '本机写入量与平台实际接收量可能不同。'));
  return panel;
}

// The search field and paging controls survive polling. Keep the snapshot with
// this view, so navigating away (including locking) also drops the filter.
const monitorLists = new WeakMap();

function createMonitorList(root, kind) {
  const overview = element('div');
  const controls = element('div', 'monitor-tools');
  const cards = element('div', 'monitor-cards');
  const footer = element('div');
  const search = element('input', 'monitor-search');
  search.type = 'search';
  search.placeholder = '搜索来源、通道、GB 目标或设备 ID';
  search.setAttribute('aria-label', search.placeholder);
  search.autocomplete = 'off';
  const tabs = element('div', 'monitor-filters');
  tabs.setAttribute('role', 'group');
  tabs.setAttribute('aria-label', '筛选视频源');
  function pageControls(bottom) {
    const pager = element('div', 'monitor-pager');
    const count = element('span', 'monitor-count');
    if (!bottom) count.setAttribute('role', 'status');
    const prev = button('上一页', () => turn(-1, bottom), 'quiet');
    const next = button('下一页', () => turn(1, bottom), 'quiet');
    pager.append(count, prev, next);
    return {pager, count, prev, next};
  }
  const first = pageControls(false);
  const last = pageControls(true);
  controls.append(tabs, search, first.pager);
  root.replaceChildren(overview, controls, cards, last.pager, footer);

  const pageSize = 10;
  let sources, alerts, card, headings;
  let offset = 0;
  let selected = 'all';
  let query = '';
  const filters = [
    ['all', '全部', () => true],
    ['streaming', '活跃', source => source.state === 'streaming'],
    ['alerts', '有告警', source => alerts.has(source.id)],
    ['sessions', 'GB 点播', source => source.sessions > 0]
  ].map(([id, label, matches]) => {
    const control = button(label, () => {
      selected = id;
      offset = 0;
      draw();
    });
    control.dataset.filter = id;
    tabs.append(control);
    return {id, label, matches, control};
  });

  function matchesText(source) {
    const match = value => value?.toLowerCase().includes(query);
    return !query || match(source.id) || source.targets?.some(target => match(target.id) || match(target.device_id)) ||
      source.virtual_channels?.some(channel => match(channel.id) || match(channel.name) || match(channel.channel_id)) ||
      source.children?.some(matchesText);
  }

  function draw() {
    const activeControl = document.activeElement;
    const restoreFocus = controls.contains(activeControl) || cards.contains(activeControl) || last.pager.contains(activeControl);
    const found = query ? sources.filter(matchesText) : sources;
    let rows = found;
    for (const {id, label, matches, control} of filters) {
      const active = id === selected;
      const count = id === 'all' ? found.length : found.reduce((n, source) => n + Number(matches(source)), 0);
      const pressed = String(active);
      const text = label + ' ' + count;
      if (control.getAttribute('aria-pressed') !== pressed) control.setAttribute('aria-pressed', pressed);
      if (control.textContent !== text) control.textContent = text;
      if (active && id !== 'all') rows = found.filter(matches);
      if (id === 'sessions') control.hidden = !active && !sources.some(s => s.sessions || s.targets?.length || s.children?.length);
    }
    controls.hidden = sources.length < 3 && selected === 'all' && !search.value && !controls.contains(document.activeElement);
    const maxOffset = Math.max(0, Math.ceil(rows.length / pageSize) - 1) * pageSize;
    offset = Math.max(0, Math.min(maxOffset, offset));
    const end = Math.min(offset + pageSize, rows.length);
    const range = maxOffset ? (offset + 1) + '–' + end + ' / ' : '';
    const countText = range + rows.length + ' 路';
    last.pager.hidden = !maxOffset;
    for (const {count, prev, next} of [first, last]) {
      if (count.textContent !== countText) count.textContent = countText;
      prev.hidden = next.hidden = !maxOffset;
      prev.disabled = offset === 0;
      next.disabled = offset === maxOffset;
    }
    const visible = rows.slice(offset, end).map(source => card(source, alerts.get(source.id) || []));
    if (visible.length && headings) visible.unshift(headings);
    if (!visible.length) {
      const empty = element('div', 'monitor-empty');
      empty.append(element('span', '', '没有匹配的视频源'), button('清除筛选', () => {
        reset();
        search.focus({preventScroll: true});
        draw();
      }, 'quiet'));
      visible.push(empty);
    }
    updateMonitor(visible, cards);
    if (restoreFocus && document.activeElement === document.body && !controls.hidden) {
      search.focus({preventScroll: true});
    }
  }

  function reset() {
    offset = 0;
    selected = 'all';
    query = search.value = '';
  }

  function turn(direction, bottom) {
    offset += direction * pageSize;
    draw();
    const {prev, next} = first;
    const action = direction > 0 ? next : prev;
    if (action.disabled || bottom) {
      const focus = action.disabled ? (direction > 0 ? prev : next) : action;
      focus.focus({preventScroll: true});
    }
    if (bottom) scrollToMonitor(controls);
  }

  function scrollToMonitor(item) {
    const top = item.getBoundingClientRect().top + window.scrollY;
    window.scrollTo(0, top - toolbar.offsetHeight - 12);
  }

  function applySearch() {
    const text = search.value.trim().toLowerCase();
    if (query === text) return;
    query = text;
    offset = 0;
    draw();
  }
  search.oninput = event => { if (!event.isComposing) applySearch(); };
  search.addEventListener('compositionend', applySearch);

  let locatedScroll;
  function locate({source: id, target, device}) {
    const index = sources.findIndex(source => source.id === id);
    if (index < 0) return;
    reset();
    offset = Math.floor(index / pageSize) * pageSize;
    draw();
    const item = [...cards.querySelectorAll('.source-status')].find(node => node.dataset.source === id);
    if (!item) return;
    // monitorBinding only assigns this pair to unambiguous targets.
    const key = JSON.stringify([target, device]);
    const row = target && device && [...item.querySelectorAll('.target-state')].find(node => node.dataset.target === key);
    const destination = row || item;
    destination.focus({preventScroll: true});
    scrollToMonitor(destination);
    locatedScroll = row ? window.scrollY : undefined;
  }

  function update(result, groups, renderCard, trailing, header) {
    sources = result.sources;
    alerts = new Map();
    for (const alert of result.alerts || []) {
      if (!alerts.has(alert.source)) alerts.set(alert.source, []);
      alerts.get(alert.source).push(alert);
    }
    card = renderCard;
    headings = header;
    // Keep the located row stable across reordering until the operator
    // moves focus or scrolls to a different part of the page.
    const focused = document.activeElement;
    const anchor = locatedScroll != null && locatedScroll === window.scrollY && cards.contains(focused) && focused.matches('.target-state');
    const top = anchor && focused.getBoundingClientRect().top;
    updateMonitor(groups, overview);
    draw();
    if (trailing.length || footer.childElementCount) updateMonitor(trailing, footer);
    if (anchor && document.activeElement.matches('.target-state')) {
      const shift = document.activeElement.getBoundingClientRect().top - top;
      if (Math.abs(shift) >= 1) window.scrollBy(0, shift);
      locatedScroll = window.scrollY;
    } else locatedScroll = undefined;
  }
  return {kind, controls, update, locate};
}

function monitorList(kind) {
  const root = $('live');
  let list = monitorLists.get(root);
  if (list?.kind !== kind || !root.contains(list.controls)) {
    list = createMonitorList(root, kind);
    monitorLists.set(root, list);
  }
  return list;
}

const encodingStates = {idle: '空闲', queued: '等待名额', waiting_keyframe: '等待关键帧',
  encoding: '编码中', retrying: '重试中', standby: '占位画面'};

function flowRate(flow, key, unit) {
  const value = sampledFlowValue(flow, key);
  return value == null ? '待采样' : value + ' ' + unit;
}

function sampledFlowValue(flow, key) {
  return flow[key] ?? (flow.rate_sampled ? 0 : null);
}

function gbWriteRate(target) {
  const label = target.sessions > 1 || target.virtual_channels?.length ? 'GB 写出合计' : 'GB 写出';
  return label + ' ' + flowRate(target, 'fps', 'fps');
}

function gbMediaPhase(target) {
  if (target.state === 'disabled' || target.state === 'scheduled' || target.playback_paused) return '';
  if (target.sessions) {
    const waiting = target.awaiting_first_video || (target.first_frame_wait_seconds ? 1 : 0);
    if (waiting) {
      const elapsed = target.first_frame_wait_seconds ? ' · 最长 ' + target.first_frame_wait_seconds + ' 秒' : '';
      return waiting + ' 路等待首帧写出' + elapsed;
    }
    if (target.video_gap_seconds > 0) return '距最近写出 ' + target.video_gap_seconds + ' 秒';
    return gbWriteRate(target);
  }
  if (target.pending_acks) return '等待平台 ACK';
  if (target.state === 'registered') return '等待平台点播';
  return '';
}

// A Catalog registration has one aggregate on the status page, but its
// dialogs can feed different branches. Match the current snapshot's target
// position, since two registrars can have identical labels and device IDs.
function topologyCalls(result, media) {
  const calls = new Map();
  if (!media.playbacks.size) return calls;
  const sources = new Map(result.sources.map(source => [source.id, source.targets]));
  for (const call of result.playbacks || []) {
    const row = media.playbacks.get(call.id);
    if (!row?.target_number || call.closed_ms != null) continue;
    const target = sources.get(call.source)?.[row.target_number - 1];
    if (!target || target.id !== call.target) continue;
    if (!calls.has(target)) calls.set(target, []);
    calls.get(target).push({row, stage: call.stage});
  }
  return calls;
}

function topologyCallSummary(target, calls, window, channel = '') {
  const count = (target.sessions || 0) + (target.pending_acks || 0);
  if (!count) return gbMediaPhase(target);
  // The INVITE history is bounded. With incomplete coverage, even a branch
  // with no recent row could still have a long-running viewer.
  if (calls?.length !== count) return target.virtual_channels?.length ? '点播归属待采样' : gbMediaPhase(target);
  // A reload can publish the new route between collecting the two snapshots.
  if (calls.some(({row}) => row.channel ? !target.virtual_channels?.includes(row.channel)
    : (row.filter || '') !== (target.filter || ''))) return '点播归属待采样';
  const matches = calls.filter(({row}) => (row.channel || '') === channel);
  if (!matches.length) return '等待平台点播';
  if (matches.length === 1) {
    const {row, stage} = matches[0];
    const rate = row.written_frames == null && stage !== 'streaming' && callStages[stage]
      ? callStages[stage] : '写出 ' + mediaWindowRate(row.written_frames, window);
    return '点播 ' + row.id + ' · ' + rate;
  }
  const frames = matches.every(({row}) => row.written_frames != null)
    ? matches.reduce((sum, {row}) => sum + row.written_frames, 0) : null;
  return matches.length + ' 路点播 · 写出合计 ' + mediaWindowRate(frames, window);
}

function branchSummary(branch, interval, window) {
  if (interval) {
    const fields = [encodingStates[interval.state] || '等待采样'];
    if (interval.state === 'encoding') {
      fields.push('编码产出 ' + mediaWindowRate(interval.output_frames, window));
      if (interval.queue?.queued > 0) fields.push('排队 ' + mediaWindowFrames(interval.queue.queued));
      if (interval.skipped_frames > 0) fields.push('自适应跳过 ' + mediaWindowFrames(interval.skipped_frames));
    }
    return fields.join(' · ');
  }
  if (!branch) return '共享编码';
  const fields = [encodingStates[branch.state] || '等待采样'];
  if (branch.state === 'encoding') {
    if (branch.startup && branch.startup.total_ms == null) fields.push('等待首帧输出');
    else if (window) fields.push('编码产出 暂无采样');
    else if (branch.rate_sampled) fields.push('编码产出 ' + branch.output_fps.toFixed(1) + ' fps');
    else fields.push('帧率采样中');
    if ((!branch.startup || branch.startup.total_ms != null) && branch.latency_ms != null) fields.push('处理延迟 ' + branch.latency_ms + ' ms');
  }
  if (branch.adaptive) fields.push('自适应选帧已启用');
  return fields.join(' · ');
}

// Only independently registered channels have their own status row. Attach
// those rows to their actual input for topology without altering /api/status.
function topologySnapshot(result) {
  const children = new Map();
  const parents = new Map();
  const ids = new Set(result.sources.map(source => source.id));
  for (const source of result.sources) {
    const [parent, channel] = source.id.split('#');
    if (!channel || !ids.has(parent)) continue;
    if (!children.has(parent)) children.set(parent, []);
    children.get(parent).push(source);
    parents.set(source.id, parent);
  }
  if (!children.size) return result;
  const sources = [];
  for (const source of result.sources) {
    if (parents.has(source.id)) continue;
    const nested = children.get(source.id);
    if (nested) {
      const sessions = nested.reduce((sum, child) => sum + (child.sessions || 0), source.sessions || 0);
      sources.push({...source, sessions, children: nested});
    } else sources.push(source);
  }
  const alerts = (result.alerts || []).map(alert => parents.has(alert.source)
    ? {...alert, registration: alert.source, source: parents.get(alert.source)} : alert);
  return {...result, sources, alerts};
}

// Keep the distinguishing suffix in view. Preserve the complete ID for
// selection, keyboard focus and touch inspection on non-editable targets.
function compactTargetID(node) {
  const name = node.textContent;
  if (name.length <= 16) return;
  node.classList.add('monitor-id');
  node.title = name;
  node.replaceChildren(element('span', '', name.slice(0, -6)), name.slice(-6));
  if (!node.closest('button')) node.tabIndex = 0;
}

function showTopology(result) {
  if (!result.running || !result.sources?.length) {
    $('flow-details')?.close();
    monitorLists.delete($('live'));
    const title = result.running ? '暂无视频源' : '网关尚未运行';
    const hint = result.running ? '添加视频源并应用配置后，可在此查看流向。' : '随网关启动工作台后可查看流向。';
    const empty = element('section', 'panel topology-empty');
    empty.append(element('h2', '', title), element('p', 'description', hint));
    return updateMonitor([empty]);
  }
  const media = mediaWindowIndex(result.media_window);
  const calls = topologyCalls(result, media);
  result = topologySnapshot(result);
  const processes = new Map();
  for (const item of result.processing || []) {
    const [source, channel] = item.source.split('#');
    processes.set(media.key(source, item.filter, channel), item);
  }
  const compositeInputs = new Map();
  for (const [index, candidate] of config.sources.entries()) {
    for (const id of new Set(candidate.composite?.sources || [])) {
      if (!compositeInputs.has(id)) compositeInputs.set(id, []);
      compositeInputs.get(id).push({id: candidate.id, index});
    }
  }
  const period = media.window ? '采样 ' + mediaWindowPeriod(media.window) : '';
  const nodes = period ? [element('p', 'description topology-description', period)] : [];
  const headings = element('div', 'flow-headings');
  headings.setAttribute('aria-hidden', 'true');
  for (const label of ['视频源', '处理分支', '输出']) headings.append(element('span', '', label));
  function node(title, detail, go, issue = false) {
    const item = go && !readOnlyMode ? button('', go) : element('div');
    item.dataset.node = title;
    item.className = 'flow-node' + (issue ? ' fault' : '');
    const description = element('small');
    if (Array.isArray(detail)) {
      // Keep a metric with its unit when a narrow destination wraps.
      for (const field of detail) {
        if (description.childElementCount) description.append(' · ');
        description.append(element('span', '', field));
      }
    } else description.textContent = detail;
    const label = element('strong', '', title);
    item.append(label, description);
    if (Array.isArray(detail)) compactTargetID(label);
    return item;
  }
  function renderSource(source, alerts) {
    const {index, settings, targets, open, nested} = monitorBinding(source);
    const section = element('section', 'panel flow');
    section.dataset.source = source.id;
    const program = source.virtual_program;
    const inputRate = media.window ? mediaWindowRate(media.inputs.get(source.id)?.frames, media.window) : flowRate(source, 'fps', 'fps');
    const fault = alerts.find(alert => !alert.target && !alert.registration);
    const desc = [stateBadge(source.state, false, program).textContent, source.video_codec, inputRate,
      flowRate(source, 'kbps', 'kbps'), monitorAlertReason(fault)].filter(Boolean).join(' · ');
    const origin = element('div', 'flow-origin');
    const input = node(source.id, desc, settings && (() => open(program ? 'monitor' : 'input')), fault);
    const inspect = button('链路详情', () => openFlowDetails(source.id, result, media, processes), 'flow-inspect');
    inspect.setAttribute('aria-label', '链路详情 · ' + source.id);
    inspect.setAttribute('aria-haspopup', 'dialog');
    origin.append(input, inspect);
    section.append(origin);
    const branches = element('div', 'branches');
    const groups = new Map();
    function add(filter, output) {
      if (!groups.has(filter)) groups.set(filter, []);
      groups.get(filter).push(output);
    }
    function addTarget({target, key, configure}, registration, branch) {
      const alert = alerts.find(a => (a.registration || a.source) === registration &&
        a.target === target.id && (!a.device || a.device === target.device_id));
      const shared = target.virtual_channels?.length;
      const detail = ['设备 ' + (target.device_id || '未提供'), stateBadge(target.state, true).textContent,
        target.playback_paused && '已暂停点播', shared && '主通道', topologyCallSummary(target, calls.get(target), media.window),
        !shared && target.rate_sampled && flowRate(target, 'kbps', 'kbps'),
        !shared && target.first_video_ms && '首帧 ' + target.first_video_ms + ' ms',
        !shared && target.max_video_gap_ms && '最长间隔 ' + target.max_video_gap_ms + ' ms',
        alert?.reason !== 'registration_retry' && monitorAlertReason(alert)].filter(Boolean);
      const output = node('GB · ' + (target.id || '未命名目标'), detail, configure, target.state === 'retrying' || alert);
      output.dataset.target = JSON.stringify([registration, key]);
      add(branch, output);
    }
    for (const entry of targets) {
      addTarget(entry, source.id, entry.target.filter || '');
      for (const channel of entry.target.virtual_channels || []) {
        const state = topologyCallSummary(entry.target, calls.get(entry.target), media.window, channel);
        const detail = ['共用注册', entry.target.device_id, state].filter(Boolean);
        const catalog = node('GB 目录 · ' + entry.target.id, detail, entry.configure);
        catalog.dataset.target = entry.key;
        add('#' + channel, catalog);
      }
    }
    const channels = new Map((source.children || []).map(child => [child.id, child]));
    for (const channel of source.virtual_channels || []) {
      const id = source.id + '#' + channel.id;
      if (!channels.has(id)) channels.set(id, {id});
    }
    const channelBindings = new Map();
    for (const child of channels.values()) {
      const branch = child.id.slice(source.id.length);
      const binding = monitorBinding(child);
      channelBindings.set(branch, binding);
      for (const entry of binding.targets) addTarget(entry, child.id, branch);
      binding.settings?.rtsp_outputs?.forEach((out, i) => add(branch, node('RTSP · ' + (out.path || '发布 ' + (i + 1)),
        '编辑配置路由', () => binding.open('outputs', i))));
      if (result.recordings?.[child.id]?.enabled) add(branch, node('本地录像', 'PS', binding.settings && (() => binding.open())));
    }
    if (settings) {
      for (const [kind, entries, tab] of [['RTSP', settings.rtsp_outputs, 'outputs'], ['SRT', settings.srt_outputs, 'srt'], ['WHIP', settings.whip_outputs, 'whip']]) {
        entries?.forEach((out, i) => add(out.filter || '', node(kind + ' · ' + (out.path || '发布 ' + (i + 1)), '编辑配置路由', () => open(tab, i))));
      }
      if (result.recordings?.[source.id]?.enabled) add('', node('本地录像', 'PS', () => open()));
    }
    for (const composite of compositeInputs.get(source.id) || []) {
      add('', node('拼接 · ' + composite.id, '编辑配置路由', () => navigate('source', composite.index)));
    }
    for (const [id, outputs] of groups) {
      const filter = config.filters.findIndex(entry => entry.id === id);
      const branch = element('div', 'branch');
      branch.dataset.branch = id;
      const destinations = element('div', 'destinations');
      destinations.append(...outputs);
      const virtual = id.startsWith('#');
      const key = virtual ? media.key(source.id, '', id.slice(1)) : media.key(source.id, id);
      const process = processes.get(key);
      let original = '原画直通';
      if (program) original = program.video_mode === 'copy' ? '素材转封装' : '素材编码';
      else if (nested) original = '虚拟通道编码';
      else if (settings?.composite) original = '拼接画面';
      const delivery = program?.clock === 'viewer' ? '独立点播' : '共享媒体';
      const title = virtual ? '虚拟通道 · ' + id.slice(1) : id || original;
      const binding = channelBindings.get(id);
      const edit = virtual ? binding?.settings && (() => binding.open()) :
        filter >= 0 && settings && (() => { filterIndex = filter; sceneIndex = -1; navigate('filters', index); });
      const interval = media.encoders.get(key);
      let summary = delivery;
      if (virtual && !process && !interval) summary = '暂无采样';
      else if (process || id) summary = branchSummary(process, interval, media.window);
      const issue = virtual && alerts.find(alert => !alert.target && alert.registration === source.id + id);
      if (issue) summary += ' · ' + monitorAlertReason(issue);
      branch.append(node(title, summary, edit, issue), destinations);
      branches.append(branch);
    }
    if (!groups.size) branches.append(element('p', 'flow-empty', '暂无输出'));
    section.append(branches);
    return section;
  }
  monitorList('topology').update(result, nodes, renderSource, [], headings);
  const dialog = $('flow-details');
  if (dialog?.open) refreshFlowDetails(dialog, result, media, processes);
}

function openFlowDetails(id, result, media, processes) {
  if (monitorRole || screen !== 'topology' || $('flow-details')) return;
  const dialog = element('dialog', 'flow-details');
  dialog.id = 'flow-details';
  dialog.dataset.flowSource = id;
  const title = element('h2', '', '链路详情 · ' + id);
  title.id = 'flow-details-title';
  title.title = title.textContent;
  dialog.setAttribute('aria-labelledby', title.id);
  const close = button('关闭', () => dialog.close());
  const picker = element('select');
  picker.setAttribute('aria-label', '点播或处理分支');
  const notice = element('p', 'flow-notice');
  notice.setAttribute('role', 'status');
  dialog.append(row(title, close), picker, notice, element('div', 'flow-report'), element('div', 'flow-actions'));
  // The list can replace its opener on every sample. Restore by source ID.
  dialog.onclose = () => {
    const restore = dialog.isConnected && screen === 'topology';
    dialog.remove();
    if (!restore) return;
    const next = [...page.querySelectorAll('.flow')].find(item => item.dataset.source === id);
    const target = next?.querySelector('.flow-inspect') || page.querySelector('.monitor-tools:not([hidden]) .monitor-search') || page.querySelector('.status-heading button');
    target?.focus({preventScroll: true});
  };
  page.append(dialog);
  refreshFlowDetails(dialog, result, media, processes);
  dialog.showModal();
}

function refreshFlowDetails(dialog, result, media, processes) {
  const id = dialog.dataset.flowSource;
  const source = result.sources.find(item => item.id === id);
  if (!source || monitorRole) return dialog.close();
  const picker = dialog.querySelector('select');
  const report = dialog.querySelector('.flow-report');
  const notice = dialog.querySelector('.flow-notice');
  const entries = new Map();
  // An INVITE number is local to a process. Do not switch to another call
  // with an identical target label, even if a restart reuses the number.
  for (const call of result.playbacks || []) {
    if (call.closed_ms != null || ['closed', 'rejected'].includes(call.stage)) continue;
    const branch = playbackBranch(call, media);
    if (branch.source !== id) continue;
    const channel = branch.channel && (call.source === id ? '共享目录 ' : '独立注册 ') + branch.channel;
    const label = ['点播 ' + call.id, 'GB ' + (call.target || '未命名目标'), channel, branch.filter, call.transport?.toUpperCase()];
    entries.set(playbackKey(call), {label: label.filter(Boolean).join(' · '), branch, call});
  }
  for (const [key, item] of processes) {
    const [parent, channel] = item.source.split('#');
    if (parent !== id) continue;
    const label = channel ? '虚拟通道 · ' + channel : '共享编码 · ' + item.filter;
    entries.set(key, {label, branch: {source: id, channel, filter: item.filter}});
  }
  entries.set('input', {label: '来源 · ' + id, branch: {source: id}});
  const previous = picker.value;
  const missing = previous && !entries.has(previous);
  const sameOptions = picker.length === entries.size && [...entries].every(([value, entry], i) =>
    picker.options[i].value === value && picker.options[i].text === entry.label);
  if (!sameOptions) {
    picker.replaceChildren(...[...entries].map(([value, entry]) => new Option(entry.label, value)));
    if (previous) picker.value = missing ? 'input' : previous;
  }
  if (missing) notice.textContent = '所选链路已离开当前采样，已切至来源。';
  else if (notice.dataset.failed) notice.textContent = '';
  delete notice.dataset.failed;
  const alerts = (result.alerts || []).filter(item => item.source === id);
  function draw() {
    const {branch, call} = entries.get(picker.value);
    const process = processes.get(media.key(id, branch.filter, branch.channel));
    const groups = [mediaWindowPanel(call, media, branch)];
    const stats = element('div', 'stats');
    stats.append(metric('最长输入间隔', source.max_input_gap_ms == null ? '—' : source.max_input_gap_ms + ' ms'),
      metric('输入重试', source.retries ?? '—'), metric('累计丢包', source.lost_packets ?? '—'), metric('GB 会话', source.sessions || 0));
    groups.push(element('h3', '', '来源'), stats);
    const queues = queueDetails([['PS 封装', source.ps_queue], ['访问单元 AU', source.au_queue]]);
    if (queues) {
      queues.dataset.branch = 'input';
      groups.push(queues);
    }
    if (process) {
      const detail = element('section', 'flow-encoder');
      detail.dataset.branch = media.key(id, branch.filter, branch.channel);
      detail.append(element('h3', '', '编码进程 · ' + (encodingStates[process.state] || '暂无采样')));
      renderProcessingDetail(detail, process);
      groups.push(detail);
    }
    if (call) {
      const output = element('section', 'flow-call');
      output.dataset.call = String(call.id);
      output.dataset.playback = playbackKey(call);
      const totals = element('div', 'stats');
      const gap = call.video_frames > 1 && call.max_video_gap_ms != null ? call.max_video_gap_ms + ' ms' : '—';
      totals.append(metric('本机写出', mediaWindowFrames(call.video_frames)), metric('最长写出间隔', gap),
        metric('队列峰值', mediaWindowFrames(call.queue_peak_frames)), metric('恢复次数', call.recoveries ?? '—'));
      output.append(element('h3', '', '点播 ' + call.id + ' · ' + (callStages[call.stage] || '等待采样')), totals);
      const queue = queueDetails([['当前点播', call.queue]]);
      if (queue) output.append(queue);
      groups.push(output);
    }
    if (alerts.length) {
      groups.push(element('h3', '', '来源当前告警'));
      for (const alert of alerts.slice(0, 8)) groups.push(element('p', 'alert', monitorAlertLabel(alert)));
      if (alerts.length > 8) groups.push(element('p', 'description', '共 ' + alerts.length + ' 条，完整列表见运行状态。'));
    }
    const actions = [];
    if (call) actions.push(button('点播诊断', () => {
      navigate('playbacks');
      $('live').dataset.playback = playbackKey(call);
    }));
    const binding = monitorBinding(source);
    if (!readOnlyMode && binding.settings) actions.push(button('来源配置', () => binding.open()));
    if (result.resources) actions.push(button('资源详情', () => navigate('resources')));
    updateMonitor(actions, dialog.querySelector('.flow-actions'));
    updateMonitor(groups, report);
  }
  picker.onchange = () => {
    if (!notice.dataset.failed) notice.textContent = '';
    draw();
    report.scrollTop = 0;
  };
  draw();
  if (missing) {
    report.scrollTop = 0;
    picker.focus({preventScroll: true});
  }
}

// Preserve selection, keyboard focus and disclosure state on refresh.
// A control belongs to the source or call identity, even if the list reorders.
function showAuthorizedStreams(result) {
  const streams = result.streams || [];
  const history = result.media?.history || [];
  const recordings = result.media?.recordings || [];
  if (preview && (!result.running || (preview.history ? !history.includes(preview.source) :
    !streams.some(item => item.id === preview.source && item.state !== 'unavailable')))) stopPreview();
  const list = element('section', 'panel authorized-streams');
  list.append(element('h2', '', monitorRole === 'viewer' ? '可预览画面' : '视频源状态'));
  if (!result.running) list.append(element('p', 'description', '网关未运行，暂时无法查看实时数据。'));
  else if (!streams.length) list.append(element('p', 'description', '此账号没有实时画面授权。'));
  for (const item of streams) {
    const entry = element('div', 'authorized-stream');
    entry.dataset.source = item.id;
    const identity = element('div');
    const facts = [item.width && item.height && item.width + ' × ' + item.height,
      item.fps && item.fps.toFixed(1) + ' fps', item.kbps && item.kbps.toFixed(0) + ' kbps'].filter(Boolean);
    identity.append(element('h3', '', item.id));
    if (facts.length) identity.append(element('small', '', facts.join(' · ')));
    entry.append(identity, stateBadge(item.state));
    if (monitorRole === 'viewer') {
      const open = button('预览', () => startPreview(item.id));
      open.setAttribute('aria-label', '预览 ' + item.id);
      open.disabled = !result.running || item.state === 'unavailable';
      entry.append(open);
    }
    list.append(entry);
  }
  const groups = streams.length || (!history.length && !recordings.length) ? [list] : [];
  if (history.length) groups.push(scopedMediaSection('历史回放', history, true, result.running));
  if (recordings.length) groups.push(scopedMediaSection('本地录像', recordings, false, result.running));
  updateMonitor(groups);
}

function scopedMediaSection(title, sources, history, running) {
  const section = element('section', 'panel');
  section.append(element('h2', '', title));
  for (const source of sources) {
    const entry = element('div', 'authorized-stream');
    entry.dataset.source = source;
    const identity = element('div');
    identity.append(element('h3', '', source));
    const actions = element('div', 'authorized-actions source-actions');
    if (history) appendHistoryActions(actions, source);
    else {
      const open = button('查看录像', () => openRecordingFiles(source));
      open.setAttribute('aria-label', '查看录像 ' + source);
      actions.append(open);
    }
    if (!running) for (const action of actions.children) action.disabled = true;
    entry.append(identity, actions);
    section.append(entry);
  }
  return section;
}

function replaySummary(receiver) {
  if (!receiver.spooling) return '补发停用，请检查存储目录和接收方配置';
  return '待补发 ' + (receiver.backlog || 0) + ' · 已补发 ' + (receiver.replayed || 0) +
    ' · 已过期 ' + (receiver.expired || 0) + ' · 存储错误 ' + (receiver.spool_errors || 0);
}

function webhookResults(recent, title = 'Webhook 投递记录', counters = '', receiver = 'primary') {
  const panel = element('details', 'webhook-results');
  const header = element('summary', '', title);
  panel.dataset.node = header.dataset.node = receiver;
  if (counters) header.append(element('small', 'delivery-counts', counters));
  const rows = element('ol');
  const labels = {sent: '已送达', http_status: '接收方拒绝', transport: '传输失败', request: '请求失败', encode: '编码失败'};
  for (const item of recent) {
    const outcome = labels[item.outcome] || '未知结果';
    const row = element('li');
    const time = new Date(item.finished_ms).toLocaleString('zh-CN', {hour12: false});
    const code = item.http_status ? ' · HTTP ' + item.http_status : '';
    row.append(element('time', '', time), element('span', item.outcome === 'sent' ? '' : 'delivery-error', outcome + code),
      element('span', '', '请求 ' + item.attempts + ' 次'), element('span', '', item.elapsed_ms + ' ms'));
    if (item.receipt) row.append(element('small', 'webhook-receipt', '工作流回执 ' + item.receipt));
    rows.append(row);
  }
  panel.append(header, recent.length ? rows : element('p', 'description', '暂无投递记录'));
  return panel;
}

function updateMonitor(groups, root = $('live')) {
  const key = node => JSON.stringify([node.closest('[data-source]')?.dataset.source,
    node.closest('[data-branch]')?.dataset.branch, node.closest('[data-playback]')?.dataset.playback, node.closest('[data-target]')?.dataset.target,
    node.dataset.node || node.getAttribute('aria-label') || (node.tagName === 'BUTTON' ? node.textContent : node.className)]);
  const active = root.contains(document.activeElement) ? document.activeElement : null;
  const focus = active && key(active);
  const disclosures = '.queue-detail, .processing-branch, .browser-check, .webhook-results, .monitor-more-alerts';
  const opened = new Set([...root.querySelectorAll(disclosures)].filter(node => node.open).map(key));
  const actions = new Map([...root.querySelectorAll('.source-actions')].map(node => [key(node), node]));
  const fragment = document.createDocumentFragment();
  fragment.append(...groups);
  for (const panel of fragment.querySelectorAll(disclosures)) panel.open = opened.has(key(panel));
  for (const controls of fragment.querySelectorAll('.source-actions')) {
    const old = actions.get(key(controls));
    if (!old) continue;
    const offset = controls.querySelector('select');
    const previous = old.querySelector('select');
    if (offset && previous) offset.value = previous.value;
    // Replacing an open native picker closes its popup, even if refocused.
    // Defer this refresh until the picker closes on browsers exposing :open.
    if (previous && offset && CSS.supports('selector(select:open)') && previous.matches(':open')) return;
  }
  // Removing a focused card during replacement can make Chromium clamp
  // scrollY to the partially emptied list. Blur while all rows still exist.
  active?.blur();
  root.replaceChildren(fragment);
  if (focus) {
    const next = [...root.querySelectorAll('button,select,summary,input,[tabindex="-1"],.monitor-id[tabindex]')].find(node => key(node) === focus);
    next?.focus({preventScroll: true});
  }
}

// Probe browser declarations on demand. Do not open a second stream, camera
// or decoder, and never infer the platform player's format from the input.
const browserChecks = new Map();
function browserPlaybackCheck(source) {
  const codec = source.codec_parameter;
  const block = element('details', 'browser-check');
  const title = element('summary', '', '播放诊断');
  title.append(element('span', '', codec));
  const content = element('div', 'browser-results');
  const remark = element('p', 'description', '按输入视频检查本机浏览器。平台转码、音频和播放器解封装需另测。');
  block.append(title, content, remark);
  block.ontoggle = async () => {
    if (!block.open || !block.isConnected || content.childElementCount) return;
    const video = document.createElement('video');
    const size = source.width && source.height ? {codedWidth: source.width, codedHeight: source.height} : {};
    const variants = codec.startsWith('hev1.') ? [codec, 'hvc1.' + codec.slice(5)] : [codec];
    const mse = variants.filter(value => window.MediaSource?.isTypeSupported?.('video/mp4; codecs="' + value + '"'));
    const decoder = metric('WebCodecs', '检测中…');
    const profile = [source.profile_idc && 'Profile ' + source.profile_idc, source.level_idc && 'Level IDC ' + source.level_idc].filter(Boolean);
    if (profile.length) content.append(metric('输入参数', profile.join(' · ')));
    content.append(decoder,
      metric('MSE · MP4 视频', mse.length ? mse.map(v => v.split('.')[0]).join(' / ') : '未声明支持'),
      metric('原生 FLV', video.canPlayType('video/x-flv') ? '可能支持' : '需播放器解封装'));
    if (!window.isSecureContext || !window.VideoDecoder?.isConfigSupported) {
      decoder.lastChild.textContent = window.isSecureContext ? '缺少接口' : '需安全上下文';
      remark.textContent = '工作台可用 FFmpeg 兼容预览。MSE 检查按输入编码，平台播放器需另测。';
      return;
    }
    const key = [codec, source.width, source.height].join('/');
    if (!browserChecks.has(key)) {
      if (browserChecks.size >= 16) browserChecks.delete(browserChecks.keys().next().value);
      const check = VideoDecoder.isConfigSupported({codec, ...size})
        .then(result => result.supported ? '声明支持' : '未声明支持').catch(() => '检测失败');
      browserChecks.set(key, check);
    }
    decoder.lastChild.textContent = await browserChecks.get(key);
  };
  return block;
}

function queueDetails(entries) {
  const available = entries.filter(([, stats]) => stats);
  if (!available.length) return null;
  const panel = element('details', 'queue-detail');
  const drops = available.reduce((sum, [, q]) => sum + (q.dropped_frames || 0), 0);
  const title = element('summary', 'queue-title', '队列详情');
  title.append(element('span', '', drops ? '累计丢弃 ' + drops + ' 帧' : '无丢弃'));
  panel.append(title);
  for (const [name, q] of available) {
    const section = element('section', 'queue-row');
    const stats = element('div', 'stats');
    stats.append(metric('当前排队', (q.queued_frames || 0) + ' 帧'),
      metric('单队列峰值', (q.peak_frames || 0) + ' 帧 · ' + Math.ceil((q.peak_bytes || 0) / 1024) + ' KiB'),
      metric('超预算大帧', q.oversized_units || 0), metric('取出时过期', q.expired_frames || 0),
      metric('视频丢弃', q.dropped_video || 0), metric('触发恢复', q.recovery_events || 0));
    section.append(element('h3', '', name), stats, element('p', 'description',
      '溢出 ' + (q.overflows || 0) + ' 次　帧数 ' + (q.frame_overflows || 0) + ' · 字节 ' + (q.byte_overflows || 0) + ' · 队龄 ' + (q.age_overflows || 0)));
    panel.append(section);
  }
  return panel;
}

// Keep numeric samples in this tab only. Hidden tabs and locked workspaces do
// not poll. A long sampling gap breaks the line instead of fabricating data.
const resourceHistory = [];
const sourceHistory = new Map();
// Local only. Never include branch names in numeric exports.
const branchHistory = new Map();
let resourceBaseline;
let inspectedSample;
let resourceMinutes = 60;
let resourceScope = 'all';
function clearResourceHistory() {
  browserChecks.clear();
  sourceHistory.clear();
  branchHistory.clear();
  resourceHistory.length = 0;
  inspectedSample = undefined;
  resourceBaseline = undefined;
  resourceMinutes = 60;
  resourceScope = 'all';
}

function visibleResources() {
  const cutoff = resourceHistory.at(-1).time - resourceMinutes * 60000;
  const start = Math.max(cutoff, resourceBaseline?.time ?? -Infinity);
  return resourceHistory.slice(resourceHistory.findIndex(sample => sample.time >= start));
}

// Keep only the last five minutes in this tab. Never carry an input trace
// through a reconnect, source removal, gateway restart or page lock.
function sampleInputs(sources, now) {
  const active = new Set();
  for (const source of sources.slice(0, 64)) {
    if (source.state !== 'streaming' || source.id.includes('#')) continue;
    active.add(source.id);
    let samples = sourceHistory.get(source.id);
    const last = samples?.at(-1);
    const retries = source.retries ?? 0;
    const backup = Boolean(source.using_backup);
    if (!last || retries !== last.retries || backup !== last.backup || source.video_frames < last.frames ||
        (source.connected_seconds || 0) < last.connected || now - last.time > 300000) {
      samples = [];
      sourceHistory.set(source.id, samples);
    } else if (now - last.time < 950) continue;
    const fps = sampledFlowValue(source, 'fps');
    const kbps = sampledFlowValue(source, 'kbps');
    if (fps == null || kbps == null) continue;
    samples.push({time: now, retries, backup, frames: source.video_frames, connected: source.connected_seconds || 0, fps, kbps});
    while (samples.length > 60 || now - samples[0].time > 300000) samples.shift();
  }
  for (const id of sourceHistory.keys()) if (!active.has(id)) sourceHistory.delete(id);
}

function inputMetric(source, key, label, unit) {
  const block = metric(label, flowRate(source, key, unit));
  const samples = sourceHistory.get(source.id);
  if (!samples || samples.length < 2) return block;
  const last = samples.at(-1);
  const seconds = Math.round((last.time - samples[0].time) / 1000);
  let min = Infinity, max = 0;
  for (const sample of samples) {
    min = Math.min(min, sample[key]);
    max = Math.max(max, sample[key]);
  }
  const canvas = element('canvas', 'input-trace');
  canvas.width = 176;
  canvas.height = 48;
  const draw = canvas.getContext('2d');
  if (!draw) return block;
  draw.strokeStyle = getComputedStyle(document.documentElement).getPropertyValue('--teal').trim();
  draw.fillStyle = draw.strokeStyle;
  draw.lineWidth = 3;
  draw.lineJoin = 'round';
  draw.beginPath();
  let previous;
  for (const sample of samples) {
    const x = 170 - 164 * (last.time - sample.time) / Math.max(60000, last.time - samples[0].time);
    const y = 42 - 34 * sample[key] / Math.max(1, max);
    if (!previous || sample.time - previous.time > 12000) {
      draw.moveTo(x, y);
      draw.fillRect(x - 2, y - 2, 4, 4);
    } else draw.lineTo(x, y);
    previous = sample;
  }
  draw.stroke();
  draw.beginPath();
  draw.arc(170, 42 - 34 * last[key] / Math.max(1, max), 5, 0, Math.PI * 2);
  draw.fill();
  const description = '最近 ' + seconds + ' 秒，' + samples.length + ' 次采样，最低 ' + min + '，最高 ' + max + ' ' + unit;
  canvas.setAttribute('role', 'img');
  canvas.setAttribute('aria-label', label + '趋势，' + description);
  block.title = description;
  block.classList.add('input-metric');
  block.append(canvas);
  return block;
}

function encoderLatency(item) {
  if (item.state === 'encoding' && (!item.startup || item.startup.output_ms != null)) return item.latency_ms;
}

function sampleBranches(sample, workers) {
  for (const previous of branchHistory.keys()) {
    if (sample.time - previous.time <= 300000) break;
    branchHistory.delete(previous);
  }
  if (!workers.size) return;
  const readings = [];
  for (const item of workers.values()) {
    if (readings.length === 16) break;
    readings.push({name: [item.source, item.filter].filter(Boolean).join(' / '), pid: item.pid,
      fps: item.rate_sampled ? item.output_fps : null, queue: item.input_queue?.queued_frames ?? 0,
      latency: encoderLatency(item), cpu: item.cpu_percent, rss: item.rss_mib});
  }
  branchHistory.set(sample, readings);
  if (branchHistory.size > 60) branchHistory.delete(branchHistory.keys().next().value);
}

function updateBranchReadings(panel, sample) {
  const readings = branchHistory.get(sample);
  if (!readings) {
    panel.replaceChildren(element('p', 'description', sample.encoders ? '分支明细已过期，保留进程汇总。' : '此时没有编码进程。'));
    return;
  }
  const title = element('h3', '', '采样时的编码分支' + (sample.encoders > readings.length ? '（前 16 个进程）' : ''));
  const list = element('div', 'branch-readings');
  for (const item of readings) {
    const row = element('div', 'branch-reading');
    const name = element('strong', '', item.name);
    name.append(element('small', '', 'PID ' + item.pid));
    row.append(name);
    for (const [label, value, digits, unit] of [['编码产出 fps', item.fps, 1, ''], ['排队', item.queue, 0, ' 帧'],
      ['处理延迟', item.latency, 0, ' ms'], ['CPU', item.cpu, 1, '%'], ['常驻内存', item.rss, 1, ' MiB']]) {
      const field = element('span');
      field.append(element('small', '', label), document.createTextNode(formatMeasure(value, digits, unit)));
      row.append(field);
    }
    list.append(row);
  }
  panel.replaceChildren(title, list);
}

function sampleResources(result) {
  const r = result.resources;
  if (!r || !result.running) return clearResourceHistory();
  const now = performance.now();
  const last = resourceHistory.at(-1);
  if (last && result.uptime_seconds < last.uptime) clearResourceHistory();
  else if (last && now - last.time < 950) return;
  sampleInputs(result.sources || [], now);
  let streaming = 0, gbSessions = 0, inputKbps = 0;
  for (const source of result.sources || []) {
    gbSessions += source.sessions ?? 0;
    if (source.state === 'streaming') {
      streaming++;
      inputKbps += source.kbps ?? 0;
    }
  }
  // Store only aggregate scalar counters. A branch can disappear between polls.
  const workers = new Map();
  for (const item of result.processing || []) {
    if (item.pid) workers.set(item.pid, item);
  }
  let encoderQueue = 0;
  let encoderLatencyMS;
  let adaptiveWorkers = 0;
  let encoderRSS = 0;
  let encoderCPU = 0;
  for (const item of workers.values()) {
    encoderQueue += item.input_queue?.queued_frames ?? 0;
    if (item.adaptive) adaptiveWorkers++;
    const latency = encoderLatency(item);
    if (Number.isFinite(latency)) encoderLatencyMS = Math.max(encoderLatencyMS ?? 0, latency);
    encoderRSS += item.rss_mib ?? NaN;
    encoderCPU += item.cpu_percent ?? NaN;
  }
  const previous = resourceHistory.at(-1);
  let gcIntervalMS;
  if (previous && now - previous.time <= 12000 && r.gc_pause_ms_total >= previous.gcPauseMS) {
    gcIntervalMS = Number((r.gc_pause_ms_total - previous.gcPauseMS).toFixed(3));
  }
  const preview = result.preview_decoders;
  resourceHistory.push({time: now, at: Date.now(), streaming, gbSessions, inputKbps, encoders: workers.size,
    previewWorkers: preview?.active,
    previewViewers: preview?.viewers || 0,
    previewCPU: preview?.active === 0 ? 0 : preview?.cpu_percent,
    previewRSS: preview?.active === 0 ? 0 : preview?.rss_mib,
    encoderQueue, encoderLatencyMS, adaptiveWorkers, gcIntervalMS,
    encoderRSS: Number.isFinite(encoderRSS) ? encoderRSS : undefined,
    encoderCPU: Number.isFinite(encoderCPU) ? encoderCPU : undefined,
    gcCycles: r.gc_cycles, gcPauseMS: r.gc_pause_ms_total, uptime: result.uptime_seconds, cpu: r.cpu_percent, rss: r.rss_mib,
    private: r.private_mib, privateRSS: r.private_rss_mib, heap: r.live_heap_mib, runtime: r.runtime_sys_mib,
    gcLive: r.gc_live_mib, released: r.heap_released_mib, goroutines: r.goroutines,
    goRetained: r.go_retained_mib, heapFree: r.heap_free_mib, heapUnused: r.heap_unused_mib, heapStacks: r.heap_stacks_mib,
    heapAllocRate: r.heap_alloc_mib_per_second, peakRSS: r.peak_rss_mib, peakPrivate: r.peak_private_mib,
    handles: r.handles ?? r.open_fds, sockets: r.open_sockets, endpoints: r.network_endpoints, threads: r.threads});
  sampleBranches(resourceHistory.at(-1), workers);
  while (resourceHistory.length > 720 || now - resourceHistory[0].time > 3600000) resourceHistory.shift();
  if (inspectedSample && inspectedSample.time < resourceHistory[0].time) inspectedSample = undefined;
  if (resourceBaseline && resourceBaseline.time < resourceHistory[0].time) resourceBaseline = undefined;
}

function exportResourceHistory() {
  const samples = visibleResources().map(({time, ...counters}) => counters);
  const data = JSON.stringify({version: 1, samples});
  download(new Blob([data], {type: 'application/json'}), 'streambridge-resources.json');
}

function formatMeasure(value, digits, unit) {
  return Number.isFinite(value) ? value.toFixed(digits) + unit : '暂无数据';
}

function resourceChart(samples, key, title, unit, digits = 0) {
  let initial;
  let peak = 0;
  for (const sample of samples) {
    if (!Number.isFinite(sample[key])) continue;
    initial ??= sample[key];
    peak = Math.max(peak, sample[key]);
  }
  if (initial == null) return null;
  const panel = element('section', 'resource-chart');
  panel.dataset.measure = key;
  panel.dataset.unit = unit;
  panel.dataset.digits = digits;
  const last = samples.at(-1);
  panel.append(element('h3', '', title), element('strong', '', formatMeasure(last[key], digits, unit)));
  if (samples.length < 2) return panel;
  // Reuse backing stores only while the monitor is visible.
  let canvas = document.getElementById('trend-' + key);
  if (!canvas) {
    canvas = element('canvas');
    canvas.id = 'trend-' + key;
    canvas.width = 480;
    canvas.height = 68;
  }
  canvas.setAttribute('aria-hidden', 'true');
  const draw = canvas.getContext('2d');
  if (!draw) return panel;
  draw.setTransform(canvas.width / 640, 0, 0, canvas.height / 112, 0, 0);
  draw.clearRect(0, 0, 640, 112);
  draw.strokeStyle = getComputedStyle(document.documentElement).getPropertyValue('--teal').trim();
  draw.fillStyle = draw.strokeStyle;
  draw.lineWidth = 3;
  draw.lineJoin = 'round';
  draw.beginPath();
  const start = samples[0].time;
  const windowMS = Math.max(1, last.time - start);
  let previous;
  for (const sample of samples) {
    if (!Number.isFinite(sample[key])) {
      previous = undefined;
      continue;
    }
    const x = 5 + (sample.time - start) * 630 / windowMS;
    const y = 105 - 96 * sample[key] / Math.max(1, peak);
    if (!previous || sample.time - previous.time > 12000) {
      draw.moveTo(x, y);
      draw.fillRect(x - 3, y - 3, 6, 6);
    } else draw.lineTo(x, y);
    previous = sample;
  }
  draw.stroke();
  const range = element('small', 'resource-range');
  range.append(element('span', '', '初始 ' + initial.toFixed(digits)), element('span', '', '峰值 ' + peak.toFixed(digits)));
  if (Number.isFinite(last[key]) && Number.isFinite(samples[0][key])) {
    const change = Number((last[key] - initial).toFixed(digits));
    range.append(element('span', '', '变化 ' + (change > 0 ? '+' : '') + change.toFixed(digits)));
  }
  const plot = element('div', 'resource-plot');
  plot.append(canvas);
  panel.append(plot, range);
  return panel;
}

// Scrubbing only updates the numbers and cursor. The plot and its time axis
// stay fixed until the next sample, even when some measures are unavailable.
function resourceInspector(samples) {
  const inspector = element('div', 'resource-inspector');
  const range = element('input');
  range.type = 'range';
  range.min = 0;
  range.max = samples.length - 1;
  range.setAttribute('aria-label', '查看历史采样');
  const latest = samples.at(-1);
  const label = element('span');
  const resume = button('回到实时', () => select(latest), 'quiet');
  const note = element('small', 'resource-sample-note', '图表数值对应所选时刻，进程详情与预算显示当前状态。');
  inspector.append(label, range, resume, note);
  function select(sample) {
    const live = sample === latest;
    inspectedSample = live ? undefined : sample;
    range.value = samples.indexOf(sample);
    const clock = new Date(sample.at).toLocaleTimeString('zh-CN', {hour12: false});
    label.textContent = (live ? '实时 ' : '历史 ') + clock;
    range.setAttribute('aria-valuetext', label.textContent);
    resume.disabled = live;
    note.hidden = live;
    const fraction = (sample.time - samples[0].time) / Math.max(1, latest.time - samples[0].time);
    const root = $('live');
    root.classList.toggle('inspecting', !live);
    const branches = root.querySelector('.branch-history');
    if (branches) {
      branches.hidden = live;
      if (!live) updateBranchReadings(branches, sample);
    }
    root.style.setProperty('--sample-x', (5 + fraction * 630) / 6.4 + '%');
    for (const value of root.querySelectorAll('.resource-load dd')) {
      value.textContent = formatMeasure(sample[value.dataset.load], 0, '');
    }
    for (const chart of root.querySelectorAll('[data-measure]')) {
      const {measure, unit, digits} = chart.dataset;
      const value = sample[measure];
      const reading = chart.querySelector('strong');
      const text = formatMeasure(value, Number(digits), unit);
      if (reading.textContent !== text) reading.textContent = text;
    }
  }
  range.oninput = () => select(samples[range.valueAsNumber]);
  return {inspector, sync: () => select(samples.includes(inspectedSample) ? inspectedSample : latest)};
}

function showResources(result) {
  const r = result.resources;
  if (!r || !result.running) return updateMonitor([element('p', 'hint', '随网关启动工作台后可查看资源采样。')]);
  const samples = visibleResources();
  const dragging = $('live').querySelector('.resource-inspector input:active');
  if (dragging) return;
  const baseline = button(resourceBaseline ? '清除基线' : '标记基线', () => {
    resourceBaseline = resourceBaseline ? undefined : resourceHistory.at(-1);
    showResources(result);
    $('resource-baseline')?.focus({preventScroll: true});
  });
  baseline.id = 'resource-baseline';
  baseline.title = '以最新采样为起点，对比点播或预览前后的资源变化';
  const hasPreview = samples.some(sample => sample.previewWorkers || sample.previewViewers);
  const hasProcessing = result.processing?.length || samples.some(sample => sample.encoders);
  const scopes = [['all', '全部'], ['gateway', '网关']];
  if (hasProcessing) scopes.push(['encoder', '滤镜编码']);
  if (hasPreview) scopes.push(['preview', '预览解码']);
  if (!scopes.some(([key]) => key === resourceScope)) resourceScope = 'all';
  const filters = element('div', 'resource-scopes');
  filters.setAttribute('role', 'group');
  filters.setAttribute('aria-label', '进程范围');
  for (const [key, label] of scopes) {
    const option = button(label, () => {
      resourceScope = key;
      showResources(result);
    });
    option.setAttribute('aria-pressed', String(key === resourceScope));
    filters.append(option);
  }
  const toolbar = element('section', 'panel resource-toolbar');
  const elapsed = (samples.at(-1).time - samples[0].time) / 1000;
  const windows = element('div', 'trend-windows');
  windows.setAttribute('role', 'group');
  windows.setAttribute('aria-label', '采样时间范围');
  for (const minutes of [5, 15, 60]) {
    const option = button(minutes + ' 分钟', () => {
      resourceMinutes = minutes;
      showResources(result);
    });
    option.setAttribute('aria-pressed', String(minutes === resourceMinutes));
    windows.append(option);
  }
  const caption = element('p', 'description');
  const since = resourceBaseline && samples[0] === resourceBaseline
    ? '基线 ' + new Date(resourceBaseline.at).toLocaleTimeString('zh-CN', {hour12: false}) + ' · '
    : resourceBaseline ? '基线在所选范围外 · ' : '';
  let gaps = 0;
  for (let i = 1; i < samples.length; i++) {
    if (samples[i].time - samples[i - 1].time > 12000) gaps++;
  }
  caption.textContent = since + samples.length + ' 次采样 · ' + duration(Math.floor(elapsed)) +
    (gaps ? ' · 采样中断 ' + gaps + ' 次' : '') + ' · 峰值和变化按所选时段计算';
  const control = (label, controls) => {
    const group = element('div', 'resource-control');
    const title = element('small', '', label);
    title.setAttribute('aria-hidden', 'true');
    group.append(title, controls);
    return group;
  };
  toolbar.append(row(control('进程范围', filters), control('采样时间范围', windows), baseline, button('导出采样', exportResourceHistory)), caption);
  const load = element('dl', 'resource-load');
  for (const [key, label] of [['streaming', '出流源'], ['inputKbps', '源合计 kb/s'], ['gbSessions', 'GB 会话'],
      ['encoders', '滤镜进程'], ['previewWorkers', '预览进程']]) {
    if (samples.at(-1)[key] == null) continue;
    const item = element('div');
    const value = element('dd', '', formatMeasure(samples.at(-1)[key], 0, ''));
    value.dataset.load = key;
    item.append(element('dt', '', label), value);
    load.append(item);
  }
  toolbar.append(load);
  const groups = [toolbar];
  const gateway = resourceScope === 'all' || resourceScope === 'gateway';
  if (gateway) groups.push(gatewayCharts(r, samples));
  if (hasProcessing && (resourceScope === 'all' || resourceScope === 'encoder')) {
    groups.push(processingPanel(result.processing || [], samples));
  }
  if (hasPreview && (resourceScope === 'all' || resourceScope === 'preview')) {
    const preview = element('section', 'panel');
    const trends = element('div', 'resource-charts preview-charts');
    for (const spec of [['previewViewers', '直播预览连接', ''], ['previewWorkers', '解码进程', ''], ['previewCPU', '预览 CPU', '%', 1], ['previewRSS', '预览工作集 / RSS', ' MiB', 1]]) {
      const chart = resourceChart(samples, ...spec);
      if (chart) trends.append(chart);
    }
    preview.append(element('h2', '', '兼容预览'), element('p', 'description',
      '同一路画面、同一画质共享解码。连接数只统计实时 MJPEG，进程资源含历史回放。'), trends);
    groups.push(preview);
  }
  if (gateway) groups.push(runtimePanel(result, samples));
  const cursor = samples.length > 1 ? resourceInspector(samples) : null;
  if (cursor) toolbar.insertBefore(cursor.inspector, caption);
  updateMonitor(groups);
  if (cursor) cursor.sync();
  else {
    inspectedSample = undefined;
    $('live').classList.remove('inspecting');
  }
}

function gatewayCharts(r, samples) {
  const panel = element('section', 'panel');
  panel.append(element('h2', '', '网关进程'));
  const charts = element('div', 'resource-charts');
  for (const spec of [['cpu', 'CPU · 单核 100%', '%', 1], ['rss', '常驻内存', ' MiB', 1],
    ['privateRSS', '私有工作集', ' MiB', 1], ['private', r.handles ? '私有提交量' : '私有内存', ' MiB', 1],
    ['heap', 'Go 堆对象', ' MiB', 1], ['gcLive', '上次 GC 存活堆', ' MiB', 1],
    ['runtime', 'Go 运行时', ' MiB', 1], ['released', '已归还系统的堆页', ' MiB', 1],
    ['goroutines', '协程', ''], ['handles', r.handles ? '句柄' : '文件描述符', ''], ['threads', '线程', ''], ['sockets', '套接字', ''], ['endpoints', 'TCP / UDP 端点', '']]) {
    const chart = resourceChart(samples, ...spec);
    if (chart) charts.append(chart);
  }
  const memoryHint = r.handles ? '常驻内存包含共享页，私有提交量包含未驻留的内存。' : '';
  panel.append(charts, element('p', 'description', memoryHint +
    '排查增长时，比较相同负载下多次回收后的存活堆。运行时总量包含已归还的堆页。'));
  const readings = [
    ['peakRSS', '进程峰值工作集', ' MiB', '取系统记录与网关实际观察到的最大值。'],
    ['peakPrivate', '进程峰值私有提交', ' MiB', 'Windows 记录的启动以来峰值。'],
    ['goRetained', 'Go 保留量估算', ' MiB', 'Go 运行时总量减去已归还页，与实际驻留量独立。'],
    ['heapFree', '空闲未归还的堆页', ' MiB', '可被 Go 重用的完全空闲页。'],
    ['heapUnused', '在用堆页中的未使用空间', ' MiB', '正在使用的页中未被对象占用的空间。'],
    ['heapStacks', '协程栈内存', ' MiB', 'Go 在堆中为协程栈保留的内存。'],
    ['heapAllocRate', 'Go 堆分配速率', ' MiB/s', '相邻服务端采样间每秒分配总量，包含随后已释放的对象。']
  ].filter(([key]) => samples.some(sample => Number.isFinite(sample[key])));
  if (readings.length) {
    const details = element('details', 'queue-detail memory-details');
    details.append(element('summary', '', '工作集与 Go 内存构成'));
    const stats = element('div', 'stats');
    for (const [key, label, unit, hint] of readings) {
      const reading = metric(label, formatMeasure(samples.at(-1)[key], 2, unit), hint);
      reading.dataset.measure = key;
      reading.dataset.unit = unit;
      reading.dataset.digits = 2;
      stats.append(reading);
    }
    details.append(stats);
    panel.append(details);
  }
  return panel;
}

function runtimePanel(result, samples) {
  const r = result.resources;
  const detail = element('section', 'panel');
  const stats = element('div', 'stats');
  stats.append(metric('Go 并行度', r.max_procs), metric('内存软预算', r.memory_limit_mib ? r.memory_limit_mib + ' MiB' : '由运行时管理'),
    metric('GC 次数', r.gc_cycles || 0), metric('GC 累计停顿', (r.gc_pause_ms_total || 0).toFixed(1) + ' ms'));
  detail.append(element('h2', '', '运行时与编码预算'), stats);
  const pauses = resourceChart(samples, 'gcIntervalMS', '两次采样间 GC 停顿合计', ' ms', 3);
  if (pauses) detail.append(pauses);
  const limit = result.filter_limit;
  if (limit) {
    const counts = element('div', 'stats');
    counts.append(metric('编码名额占用', limit.active), metric('等待名额', limit.waiting), metric('并发上限', limit.max || '未设上限'));
    if (limit.cpu_percent != null) counts.append(metric('整机 CPU', limit.cpu_percent + '%'));
    if (limit.preview_yields) counts.append(metric('草稿预览让出名额', limit.preview_yields + ' 次'));
    detail.append(counts);
    if (limit.cpu_busy) detail.append(element('p', 'alert', 'CPU 已达准入阈值，新编码任务排队中。'));
  }
  return detail;
}

function renderProcessingDetail(detail, item) {
  if (item.pid || item.starts || item.input_frames) {
    const stats = element('div', 'stats');
    if (item.pid) stats.append(metric('进程 ID', item.pid));
    if (item.cpu_percent != null) stats.append(metric('进程 CPU', item.cpu_percent.toFixed(1) + '%'));
    if (item.rss_mib != null) stats.append(metric('常驻内存', item.rss_mib.toFixed(1) + ' MiB'));
    stats.append(metric('编码输入 / 产出 fps', item.rate_sampled ? item.input_fps.toFixed(1) + ' / ' + item.output_fps.toFixed(1) : '—'),
      metric('输入 / 输出帧', (item.input_frames || 0) + ' / ' + (item.output_frames || 0)),
      metric('当前处理延迟', encoderLatency(item) != null ? item.latency_ms + ' ms' : '—'),
      metric('最长输出间隔', (item.max_gap_ms || 0) + ' ms'), metric('自适应期间跳帧（含限帧）', item.skipped_frames || 0),
      metric('编码启动次数', item.starts || 0));
    if (item.fps_limit) stats.append(metric('模板限帧', item.fps_limit + ' fps'));
    detail.append(stats);
  }
  if (item.startup) {
    const timing = item.startup;
    const stages = element('div', 'stats');
    const ms = value => value == null ? '—' : value + ' ms';
    stages.append(metric('等待关键帧', ms(timing.keyframe_ms)), metric('启动进程', ms(timing.launch_ms)),
      metric('编码至首帧', ms(timing.output_ms)), metric('首帧合计', ms(timing.total_ms)),
      metric('首帧历史峰值', ms(timing.peak_ms || timing.total_ms)));
    detail.append(element('h3', '', '最近一次启动'), stages,
      element('p', 'description', '从获得编码名额到首帧写入共享输出。接收端播放延迟需单独测量。'));
  }
  const queue = queueDetails([['编码输入', item.input_queue]]);
  if (queue) detail.append(queue);
}

function processingPanel(processes, samples) {
  const panel = element('section', 'panel processing-panel');
  panel.append(element('h2', '', '滤镜与虚拟通道'),
    element('p', 'description', '按进程统计共享分支。CPU 每占满一个核心计 100%，进程退出后仍保留峰值。'));
  const charts = element('div', 'resource-charts encoder-charts');
  for (const spec of [['encoders', '编码进程', ''], ['encoderCPU', '编码 CPU', '%', 1], ['encoderRSS', '编码工作集 / RSS', ' MiB', 1],
    ['encoderQueue', '输入排队合计', ' 帧'], ['encoderLatencyMS', '最慢分支延迟', ' ms'], ['adaptiveWorkers', '自适应选帧进程', '']]) {
    const chart = resourceChart(samples, ...spec);
    if (chart) charts.append(chart);
  }
  const history = element('section', 'branch-history');
  history.hidden = true;
  panel.append(charts, history);
  if (processes.length) panel.append(element('h3', 'current-branches', '当前编码分支'));
  const expanded = new Set([...$('live').querySelectorAll('.processing-branch[open]')].map(node => node.closest('[data-branch]').dataset.branch));
  for (const item of processes) {
    const section = element('section', 'processing-row');
    section.dataset.branch = JSON.stringify([item.source, item.filter]);
    const detail = element('div', 'processing-detail');
    const details = element('details', 'processing-branch');
    const summary = element('summary', 'processing-summary');
    summary.append(element('strong', '', [item.source, item.filter].filter(Boolean).join(' / ')),
      element('span', item.state === 'retrying' ? 'danger' : '', branchSummary(item)));
    const queued = item.input_queue?.queued_frames;
    if (queued) summary.append(element('span', 'branch-queue', '排队 ' + queued + ' 帧'));
    details.append(summary);
    // Populate only expanded branches on each poll, before restoring nested queue focus.
    if (expanded.has(section.dataset.branch)) renderProcessingDetail(detail, item);
    details.ontoggle = () => {
      if (details.open && details.isConnected && !detail.childElementCount) renderProcessingDetail(detail, item);
    };
    details.append(detail);
    section.append(details);
    panel.append(section);
  }
  return panel;
}
