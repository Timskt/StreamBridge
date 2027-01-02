'use strict';

let closeChannelEditor;
let refreshChannelState;
let suspendChannelMedia;
const channelSourceKinds = new WeakMap();
const channelEncoderDrafts = new WeakMap();
const channelSignals = {solid:'纯色画布', bars:'校准彩条', test:'运动测试图'};
const channelCodecs = {h264:'H.264', h265:'H.265'};
const channelAudioNames = {mute:'静音', g711a:'G.711 A 律', g711u:'G.711 μ 律'};

function channelCodecName(channel) {
  return channelCodecs[channel.video_codec || 'h264'] || '未知编码';
}

function mountChannelTabs(tabs) {
  const navigation = element('div', 'channel-navigation');
  const shortcuts = element('div', 'channel-navigation-menu');
  const current = tabs.querySelector('[aria-current=page]');
  const title = '全部频道页面';
  const more = objectMenu(shortcuts, title, () => Array.from(tabs.children, control => ({
    label: control.textContent + (control === current ? ' · 当前' : ''),
    disabled: control === current,
    run: () => control.click()
  })));
  more.textContent = '全部';
  more.setAttribute('aria-label', title);
  more.title = title;
  shortcuts.append(more);
  shortcuts.hidden = true;
  navigation.append(tabs, shortcuts);
  page.append(navigation);

  // Keep the active page in view after changing orientation or collapsing
  // the sidebar. Swiping the strip itself must not jump back to that page.
  function sync() {
    shortcuts.hidden = tabs.scrollWidth <= navigation.clientWidth + 1;
    if (shortcuts.hidden) return;
    const viewport = tabs.getBoundingClientRect();
    const selected = current.getBoundingClientRect();
    if (selected.right > viewport.right) tabs.scrollLeft += selected.right - viewport.right + 8;
    else if (selected.left < viewport.left) tabs.scrollLeft -= viewport.left - selected.left + 8;
  }
  const resize = new ResizeObserver(() => {
    if (navigation.isConnected) sync();
    else resize.disconnect();
  });
  sync();
  resize.observe(navigation);
}

function channelCodecField(channel, notify) {
  const control = field(channel, 'video_codec', '频道编码', {
    choices:{h264:'H.264 · 兼容优先', h265:'H.265 · HEVC Main'}, initial:'h264', required:true, wide:true, notify
  });
  const note = control.querySelector('small');
  function guidance() {
    note.hidden = false;
    note.textContent = channel.video_codec === 'h265' ?
      '需要 FFmpeg libx265 和支持 HEVC Main 8 位 4:2:0 的接收端。编码负载较高，滤镜与拼接仍输出 H.264。切换编码可能需要重新连接。' :
      'H.264 适合多数接收端。切换编码可能需要重新连接。';
  }
  control.addEventListener('input', guidance);
  guidance();
  return control;
}

function sourceTypeChoices() {
  const grid = element('div', 'source-choices');
  const ready = directIDs().length > 0;
  function add(kind, title, description, create, enabled = true) {
    const card = button('', () => {
      dismissActionDialog?.();
      create();
    }, 'source-type');
    card.dataset.kind = kind;
    card.disabled = !enabled;
    const symbol = element('span', 'source-symbol');
    symbol.setAttribute('aria-hidden', 'true');
    card.append(symbol, element('strong', '', title), element('small', '', description));
    grid.append(card);
  }
  add('camera', '网络摄像机', '接入 RTSP 或 RTSPS 实时画面', addCameraSource);
  add('video', '本地视频', '用 MP4、MKV 或 TS 开播', () => openChannelWizard('video'));
  add('image', '图片直播', '持续展示一张 PNG 或 JPEG', () => openChannelWizard('image'));
  add('playlist', '混合播放列表', '编排多段视频、图片和直播源', () => openChannelWizard('playlist'));
  add('test', '虚拟测试信号', '用运动测试图或彩条检查链路', () => openChannelWizard('test'));
  add('composite', '多画面拼接', ready ? '组合已有视频源或同源特写' : '请先添加摄像机或共享频道', addComposite, ready);
  add('solid', '空白场景画布', '从纯色底图开始制作场景', () => openChannelWizard('solid'));
  add('batch', '批量虚拟摄像机', '批量配置 GB 设备或 RTSP 拉流路径', openChannelBatch);
  return grid;
}

function openSourceTypeDialog() {
  if (dismissActionDialog || readOnlyMode) return;
  closeMenus();
  const previous = document.activeElement;
  const dialog = element('dialog', 'action-dialog source-types');
  const title = element('h2', '', '新增视频源');
  title.id = 'source-type-title';
  dialog.setAttribute('aria-labelledby', title.id);
  const close = () => {
    if (dismissActionDialog !== close) return;
    dismissActionDialog = undefined;
    dialog.close();
    dialog.remove();
    if (previous?.isConnected) previous.focus({preventScroll:true});
  };
  dismissActionDialog = close;
  const cancel = button('×', close, 'quiet');
  cancel.setAttribute('aria-label', '关闭对话框');
  dialog.append(row(title, cancel), sourceTypeChoices());
  dialog.oncancel = event => { event.preventDefault(); close(); };
  dialog.onclose = close;
  document.body.append(dialog);
  dialog.showModal();
  dialog.querySelector('.source-type').focus();
}

function setChannelDefaults(channel) {
  if (channel.video_mode !== 'copy') {
    channel.width ||= 1280;
    channel.height ||= 720;
    channel.fps ||= 10;
    channel.bitrate_kbps ||= 1500;
  }
  channel.audio ||= 'mute';
  channel.clock ||= 'shared';
  channel.end_action ||= 'loop';
  channel.fit ||= 'contain';
  for (const item of channel.playlist || []) item.repeat ||= 1;
}

function channelEncodingFields(channel, notify = changed) {
  const number = (key, label, min, max, step = 1) => field(channel, key, label, {min, max, step, notify});
  return [channelCodecField(channel, notify),
    number('width', '宽度（像素）', 16, 3840, 2), number('height', '高度（像素）', 16, 2160, 2),
    number('fps', '帧率（fps）', 1, 30), number('bitrate_kbps', '码率（kbit/s）', 32, 64000),
    field(channel, 'audio', '音轨', {choices:channelAudioNames, notify}),
    field(channel, 'fit', '画面比例', {choices:{contain:'完整显示并补边', cover:'裁切并填满画面'}, notify})];
}

function newVirtualChannel(kind, file = '', copyAsset) {
  let number = 1;
  while (config.sources.some(source => source.id === 'channel-' + number)) number++;
  const channel = Object.hasOwn(channelSignals, kind) ? {signal:kind} :
    kind === 'playlist' ? {playlist:[{file, repeat:1}]} : {file};
  if (copyAsset) {
    const {codec, audio} = checkCopyAsset(channel, copyAsset);
    channel.video_mode = 'copy';
    channel.video_codec = codec;
    channel.audio = audio;
  }
  const source = newSource({id: 'channel-' + number, virtual_source: channel, on_demand: true});
  channelSourceKinds.set(channel, kind === 'playlist' ? 'video' : kind);
  return source;
}

function addChannelDraft(source, section, focus) {
  const index = config.sources.push(source) - 1;
  changed();
  navigate('source', index, section);
  page.querySelector(focus)?.focus({preventScroll:true});
}

function createChannel(kind, file = '', copyAsset) {
  if (readOnlyMode || !filterEnabled) return;
  addChannelDraft(newVirtualChannel(kind, file, copyAsset), kind === 'playlist' ? 'program' : 'input',
    '[data-field=id], .channel-playlist [aria-current=true]');
}

function channelVideoFile(file) {
  return assetExtensions.video.includes(file?.split('.').pop().toLowerCase());
}

function channelItemName(item) {
  if (Object.hasOwn(item, 'source')) return item.source ? '直播 · ' + item.source : '待选直播源';
  if (item.signal) return channelSignals[item.signal] || '未知信号';
  return item.file || '待选素材';
}

function channelInputAvailable(source, owner) {
  if (!source?.id || source === owner || source.disabled || source.virtual_source) return false;
  if (!source.composite) return true;
  return source.composite.sources.every(id => {
    const input = config.sources.find(entry => entry.id === id);
    // Composite inputs are direct sources in the shared configuration.
    return input && !input.disabled && !input.composite && !input.virtual_source;
  });
}

function channelUsesLiveSource(channel) {
  return channel.end_action === 'source' || Boolean(channel.playlist?.some(item => Object.hasOwn(item, 'source')));
}

function channelSourceSlots(id) {
  if (!id) return [];
  const slots = [];
  for (const entry of config.sources) {
    const channel = entry.virtual_source;
    if (!channel) continue;
    if (channel.end_source === id) slots.push({entry, target:channel, key:'end_source'});
    for (const item of channel.playlist || []) {
      if (item.source === id) slots.push({entry, target:item, key:'source'});
    }
  }
  return slots;
}

function channelSourceProblem(owner, id, filterID, sourceKey = 'source', filterKey = 'filter') {
  const input = config.sources.find(entry => entry.id === id);
  if (!channelInputAvailable(input, owner)) return ['[data-field=' + sourceKey + ']', '请选择已启用的摄像机或不含虚拟频道的拼接源。'];
  const filter = config.filters.find(entry => entry.id === filterID);
  if (filterID && !filter) return ['[data-field=' + filterKey + ']', '所选滤镜模板已不存在，请重新选择。'];
  const limited = channelInputFiltersLimited(input, owner);
  const protectedInput = channelInputProtected(input);
  if (protectedInput && limited) {
    return ['[data-field=' + filterKey + ']', '此来源需要常驻保护，当前编码预算不允许再加一个处理分支。请调整频道输出或改用符合隐私要求的来源。'];
  }
  if (protectedInput && !channelPersistentMask(filter)) {
    return ['[data-field=' + filterKey + ']', '此来源有隐私要求，请选择带启用的常驻遮罩、模糊或马赛克图层的模板。'];
  }
  if (input.composite) {
    const unsafe = input.composite.sources.findIndex((id, index) =>
      channelInputProtected(config.sources.find(source => source.id === id)) && !input.composite.tile_transforms?.[index]?.privacy_masks?.length);
    if (unsafe >= 0) return ['[data-field=' + sourceKey + ']', '请先为拼接的第 ' + (unsafe + 1) + ' 格添加隐私遮罩。'];
  }
  const outputFiltered = channelHasFilteredOutput(owner);
  if (config.filter_max_workers > 0 && input.composite && outputFiltered) {
    return ['[data-field=' + sourceKey + ']', '频道已使用输出滤镜或虚拟通道。编码并发受限时，请选择摄像机来源以避免拼接和输出处理争用编码槽位。'];
  }
  if (filterID && limited) {
    const reason = input.composite ? '拼接本身使用编码槽位' : '频道已使用输出滤镜或虚拟通道';
    return ['[data-field=' + filterKey + ']', reason + '。编码并发受限时无法再叠加输入滤镜，请调整频道或来源。'];
  }
}

function channelPersistentMask(filter) {
  return filter?.layers?.some(layer => ['mask','blur','mosaic'].includes(layer.type) && !layer.disabled && !layer.appearance);
}

function channelInputProtected(input) {
  if (!input) return false;
  const bindings = [...channelOutputBindings(input), ...(input.virtual_channels || [])];
  return bindings.some(output => hasPrivacyMask(config.filters.find(filter => filter.id === output.filter)));
}

function channelOutputBindings(source) {
  return [...(source?.targets || []), ...(source?.rtsp_outputs || []), ...(source?.srt_outputs || []), ...(source?.whip_outputs || [])];
}

function channelHasFilteredOutput(source) {
  return Boolean(source?.virtual_channels?.length || channelOutputBindings(source).some(output => output.filter));
}

function channelInputFiltersLimited(input, owner) {
  return config.filter_max_workers > 0 && (input?.composite || channelHasFilteredOutput(owner));
}

// The illustration is a static local swatch. It does not activate the
// channel clock or allocate a decoder while an operator edits a draft.
function renderChannelSignal(host, channel, editable, notify = changed) {
  const surface = element('div', 'channel-media-surface channel-signal');
  surface.setAttribute('role', 'img');
  const title = element('h2', '', editable ? '信号与底图' : '预备画面');
  const titleLine = row(title, element('small', '', '静态示意'));
  const hint = element('p', 'description');
  host.append(titleLine, surface);
  const mode = field(channel, 'signal', '信号类型', {choices:channelSignals, notify() {}});
  const color = field(channel, 'background', '背景色', {initial:'#000000', placeholder:'#000000', notify() {}});
  const text = color.querySelector('input');
  text.maxLength = 7;
  const swatch = element('input');
  swatch.type = 'color';
  swatch.setAttribute('aria-label', '选择画布颜色');
  const controls = row(swatch, color);
  controls.classList.add('channel-color');
  let previousColor = channel.background || '#000000';
  function paint() {
    const solid = channel.signal === 'solid';
    controls.hidden = !solid;
    const valid = /^#[a-f0-9]{6}$/i.test(channel.background || '#000000');
    swatch.value = valid && channel.background || '#000000';
    surface.dataset.signal = channel.signal;
    surface.setAttribute('aria-label', channelItemName(channel) + (solid ? ' ' + swatch.value : ''));
    surface.style.backgroundColor = solid ? swatch.value : '';
    text.setAttribute('aria-invalid', String(!valid));
    hint.classList.toggle('danger', !valid);
    hint.textContent = !valid ? '用 # 和六位十六进制数字填写颜色，例如 #123456。' : solid ?
      '可在输出中选择滤镜模板，用场景编排叠加文字、图片或数据。' :
      channel.signal === 'test' ? '应用后在频道直播检查画面变化和帧间隔。' : '应用后在频道直播检查彩条、比例和边缘裁切。';
  }
  if (editable) {
    host.append(mode, controls);
    mode.addEventListener('change', () => {
      if (channel.signal === 'solid') channel.background = previousColor;
      else delete channel.background;
      paint();
      notify();
    });
    function setColor(value) {
      text.value = value;
      previousColor = value || '#000000';
      if (value) channel.background = value;
      else delete channel.background;
      paint();
      notify();
    }
    swatch.oninput = () => setColor(swatch.value);
    color.addEventListener('input', () => setColor(text.value));
  } else host.append(element('p', 'channel-placed', channelItemName(channel)));
  host.append(hint);
  paint();
}

function viewerConflict(source) {
  const rec = source.recording;
  if (source.srt_outputs.length || source.whip_outputs.length) return 'SRT 或 WHIP 主动发布';
  if (source.rtsp_outputs.some(output => !Object.hasOwn(output, 'path') || output.filter)) return 'RTSP 主动发布或滤镜';
  if (source.targets.some(target => target.filter || target.virtual_channels?.length)) return 'GB 滤镜或关联通道';
  if (source.virtual_channels?.length) return '虚拟通道';
  if (source.history?.enabled || !rec.disabled && (rec.loop_segment_seconds || rec.post_event_seconds)) return '历史回放或录像';
  if (config.sources.some(entry => entry.composite?.sources.includes(source.id))) return '多画面拼接';
}

function copyModeConflict(channel) {
  if (channel.playlist?.length || channel.file && !channelVideoFile(channel.file)) return '原码直传需要单个视频素材。';
  if (channel.start_ms || channel.duration_ms) return '请先将入点和时长设为 0，使用完整视频。';
  if (channel.end_action !== 'loop' || channel.backup_file || !['viewer', 'shared'].includes(channel.clock)) {
    return '请在节目编排中选择共享或独立点播、循环播放，并清除备用图。';
  }
}

function checkCopyAsset(channel, item) {
  const mkv = item.file?.toLowerCase().endsWith('.mkv');
  const codec = item.video_codec === 'hevc' ? 'h265' : item.video_codec;
  if (!item.validated || !Object.hasOwn(channelCodecs, codec) || item.has_b_frames || item.video_rotation || !Number.isInteger(item.fps) || item.fps < 1 || item.fps > 30 ||
      item.width < 16 || item.width > 3840 || item.width % 2 || item.height < 16 || item.height > 2160 || item.height % 2 ||
      item.width * item.height * item.fps > 3840 * 2160 * 15) {
    throw new Error('直传需要无 B 帧和旋转标记的 H.264 或 H.265 视频、1–30 的整数帧率，且像素率不超过 4K × 15 fps。可在素材库生成直播副本。');
  }
  if (codec === 'h265' && !mkv) throw new Error('H.265 原码直传需要 MKV 素材。');
  if (['width','height','fps'].some(key => channel[key] && channel[key] !== item[key])) {
    throw new Error('素材与配置指定的尺寸或帧率不符。可在频道内容中改为沿用素材规格。');
  }
  const track = item.audio?.[0];
  const audio = mkv && track?.sample_rate === 8000 && track.channels === 1 &&
    ({pcm_alaw:'g711a', pcm_mulaw:'g711u'})[track.codec] || 'mute';
  if (channel.audio && channel.audio !== 'mute' && channel.audio !== audio) {
    throw new Error('首音轨必须是对应编码的 8 kHz 单声道 G.711，且素材为 MKV。可先设为静音，或在素材库生成带音轨的副本。');
  }
  return {codec, audio};
}

function channelCopyAudio(channel, signal) {
  const model = {audio:channel.audio || 'mute'};
  const control = field(model, 'audio', '音轨', {choices:channelAudioNames, notify() {}});
  const select = control.querySelector('select');
  const hint = control.querySelector('small');
  select.onchange = async () => {
    const {value} = select;
    select.value = channel.audio || 'mute';
    select.disabled = true;
    hint.hidden = true;
    try {
      if (value !== 'mute') {
        const file = channel.file;
        if (!file) throw new Error('请先选择 MKV 视频，再启用 G.711 音轨。');
        const item = await probeDirectorAsset(file, signal);
        if (signal.aborted) return;
        if (channel.file !== file || channel.video_mode !== 'copy') throw new Error('素材已更改，请重新检查。');
        checkCopyAsset({...channel, audio:value}, item);
      }
      channel.audio = select.value = value;
      changed();
    } catch (error) {
      if (!signal.aborted) {
        hint.hidden = false;
        hint.classList.add('danger');
        hint.textContent = error.message;
      }
    } finally { select.disabled = false; }
  };
  return control;
}

function channelVideoMode(channel, signal) {
  const model = {video_mode:channel.video_mode || 'encode'};
  const control = field(model, 'video_mode', '视频处理', {wide:true, choices:{encode:'重新编码 · 可调整画面和音轨', copy:'原码直传 · 沿用素材画面规格'}, notify() {}});
  const select = control.querySelector('select');
  const hint = control.querySelector('small');
  select.onchange = async () => {
    const copy = select.value === 'copy';
    select.value = channel.video_mode || 'encode';
    select.disabled = true;
    hint.hidden = false;
    hint.classList.remove('danger');
    try {
      if (copy) {
        const file = channel.file;
        const conflict = copyModeConflict(channel);
        if (conflict) throw new Error(conflict);
        let codec = 'h264';
        if (channel.file) {
          hint.textContent = '正在检查素材规格…';
          ({codec} = checkCopyAsset({}, await probeDirectorAsset(file, signal)));
          if (channel.file !== file || copyModeConflict(channel)) throw new Error('素材或片段已更改，请重新检查。');
        }
        hint.hidden = true;
        if (signal.aborted || !await confirmAction('切换到原码直传', '沿用素材的编码、尺寸、帧率和码率。音轨默认为静音，兼容的 G.711 音轨可在频道参数中启用。输出滤镜仍会单独处理。', '切换到直传', false) || signal.aborted) return;
        if (channel.file !== file || copyModeConflict(channel) || page.querySelector('.channel-media[aria-busy=true]')) {
          hint.hidden = false;
          throw new Error('素材或片段已更改，请等待当前操作完成后重新检查。');
        }
        const settings = {};
        for (const key of ['video_codec','width','height','fps','bitrate_kbps','audio','fit']) {
          settings[key] = channel[key];
          delete channel[key];
        }
        channelEncoderDrafts.set(channel, settings);
        channel.video_mode = 'copy';
        channel.video_codec = codec;
        channelSelection(channel).still = '';
      } else {
        channel.video_mode = 'encode';
        Object.assign(channel, channelEncoderDrafts.get(channel));
        channelEncoderDrafts.delete(channel);
      }
      setChannelDefaults(channel);
      changed();
      render();
      page.querySelector('[data-field=video_mode]')?.focus({preventScroll:true});
    } catch (error) {
      if (signal.aborted) return;
      hint.classList.add('danger');
      hint.textContent = error.message;
    } finally {
      select.disabled = false;
    }
  };
  return control;
}

function channelCropProblem(crop, width = 4096, height = 4096) {
  if (crop == null) return;
  const {x = 0, y = 0, width:w, height:h} = crop;
  const integer = (value, min, max) => Number.isInteger(value) && value >= min && value <= max;
  if (!integer(x, 0, width - 1) || !integer(y, 0, height - 1)) {
    return ['[data-field=crop_x]', '裁剪起点必须使用画面内的整数像素。'];
  }
  if (!integer(w, 1, width - x) || !integer(h, 1, height - y)) {
    return ['[data-field=crop_width]', '裁剪区域超出画面，请减小位置或尺寸。'];
  }
}

function channelProblem(channel, source) {
  const items = channel.signal ? [] : channel.playlist?.length ? channel.playlist : [channel];
  if (channel.signal === 'solid' && channel.background && !/^#[a-f0-9]{6}$/i.test(channel.background)) {
    return ['[data-field=background]', '请填写六位十六进制背景色，例如 #123456。'];
  }
  if (channel.persist_progress && !channelCanPersistProgress(channel)) return ['[data-field=clock]', '保留进度需要启用空闲暂停或空闲继续计时，并使用有时长的编码节目。'];
  if (channelUsesLiveSource(channel) && channel.clock === 'viewer') return ['[data-field=clock]', '直播混排与独立点播不兼容，请为频道选择共享进度。'];
  if (channelUsesLiveSource(channel) && channel.end_action === 'hold') return ['[data-field=end_action]', '直播混排不能保持末帧，请选择其他结束动作。'];
  const outside = (value, min, max) => value != null && (!Number.isInteger(value) || value < min || value > max);
  if (channel.playlist?.length && channel.order && channel.order !== 'sequence' && outside(channel.seed, 1, 2147483647)) {
    return ['[data-field=seed]', '随机种子需要 1 至 2147483647 之间的整数。', 0];
  }
  for (const [index, item] of items.entries()) {
    const prefix = channel.playlist?.length ? '节目 ' + (index + 1) + ' · ' : '';
    const live = Object.hasOwn(item, 'source');
    if (item.condition) {
      if (channel.clock === 'viewer') return ['[data-field=clock]', prefix + '按变量选材需要共享频道进度。', index];
      if (live && item.source && item.source === channel.end_source || items.some(other => other !== item && !other.condition &&
        (live ? item.source && other.source === item.source : item.file && other.file?.toLowerCase() === item.file.toLowerCase()))) {
        return ['.channel-condition summary', prefix + '设置变量条件的输入不能兼作片尾直播或无条件节目。', index];
      }
    }
    if (item.crop && (live || !channel.playlist?.length)) {
      return ['[data-field=source]', prefix + '画面裁剪只用于播放列表中的文件节目。', index];
    }
    const cropProblem = channelCropProblem(item.crop);
    if (cropProblem) return [cropProblem[0], prefix + cropProblem[1], index];
    if (item.rate_limit) {
      if (live || !channel.playlist?.length) return ['[data-field=source]', prefix + '播放频次只用于播放列表中的文件节目。', index];
      if (channel.clock === 'viewer') return ['[data-field=clock]', prefix + '播放频次需要共享频道进度。', index];
      if (channel.end_action === 'hold') return ['[data-field=end_action]', prefix + '设置播放频次时，请选择保持末帧以外的结束动作。', index];
      if (item.rate_limit.starts == null || outside(item.rate_limit.starts, 1, 100)) {
        return ['[data-field=starts]', prefix + '播放次数需要 1 至 100 之间的整数。', index];
      }
      if (item.rate_limit.window_seconds == null || outside(item.rate_limit.window_seconds, 1, 86400)) {
        return ['[data-field=window_seconds]', prefix + '滚动时间窗需要 1 至 86400 之间的整数秒数。', index];
      }
    }
    if (live) {
      const problem = channelSourceProblem(source, item.source, item.filter);
      if (problem) return [problem[0], prefix + problem[1], index];
      if (!item.duration_ms || item.duration_ms * channel.fps < 1000) {
        return ['[data-field=duration_ms]', prefix + '直播片段的时长至少为一帧。', index];
      }
    } else if (!item.file) return ['[aria-label="频道素材"]', prefix + '请选择或上传频道素材。', index];

    if (!live && (item.filter || item.variables)) {
      if (!channel.playlist?.length || !item.filter) return ['[data-field=filter]', prefix + '节目变量需要绑定文件滤镜。', index];
      if (channel.clock === 'viewer') return ['[data-field=clock]', prefix + '文件节目滤镜需要共享频道进度。', index];
      const template = (config.filters || []).find(entry => entry.id === item.filter);
      const filterProblem = fileProgramFilterProblem(template);
      if (filterProblem) return ['[data-field=filter]', prefix + filterProblem, index];
      const values = item.variables || {};
      const keys = fileProgramVariables(template);
      if (keys.length > 16 || Object.keys(values).some(key => !keys.includes(key))) {
        return ['[data-field=filter]', prefix + '节目最多支持 16 个模板变量，且必须在启用的文字层中使用。', index];
      }
      const encoder = new TextEncoder();
      for (const key of keys) {
        const value = Object.hasOwn(values, key) ? values[key] : '';
        if (typeof value !== 'string' || !value || value.includes('\u0000') || encoder.encode(value).length > 256) {
          return ['[data-program-variable=' + key + ']', prefix + '请填写 ' + key + '，长度为 1 至 256 个 UTF-8 字节。', index];
        }
      }
      for (const layer of template.layers || []) {
        if (layer.disabled || layer.type !== 'text') continue;
        const literal = layer.text || '';
        const malformed = literal.replace(fileProgramPattern, '').includes('{{program.');
        const text = literal.replace(fileProgramPattern, (_, key) => values[key]);
        if (malformed || encoder.encode(text).length > 1024) {
          return ['[data-field=filter]', prefix + '文字层需要完整的变量占位符，替换后最多 1024 个 UTF-8 字节。', index];
        }
      }
    }
    if (!live && !channelVideoFile(item.file) && !item.duration_ms && (channel.playlist?.length || channel.end_action !== 'loop')) {
      return ['[data-field=duration_ms]', prefix + '请设置图片显示时长。', index];
    }
    if (outside(item.start_ms, 0, 599999)) return ['[data-field=start_ms]', prefix + '入点需要 0 至 599999 之间的整数毫秒数。', index];
    if (outside(item.duration_ms, 0, 600000 - (item.start_ms || 0))) return ['[data-field=duration_ms]', prefix + '请填写整数毫秒数，片段结束时间不能超过 10 分钟。', index];
    if (outside(item.repeat, 1, 100)) return ['[data-field=repeat]', prefix + '连续播放次数需要 1 至 100 之间的整数。', index];
    if (outside(item.weight, 1, 100)) return ['[data-field=weight]', prefix + '每轮权重需要 1 至 100 之间的整数。', index];
    if (outside(item.speed_pct, 50, 200)) return ['[data-field=speed_pct]', prefix + '播放速度需要 50 至 200 之间的整数。', index];
    if (outside(item.volume_pct, 0, 200)) return ['[data-field=volume_pct]', prefix + '音量需要 0 至 200 之间的整数。', index];
    for (const key of ['fade_in_ms', 'fade_out_ms']) {
      if (outside(item[key], 0, 5000)) return ['[data-field=' + key + ']', prefix + '淡入和淡出时长需要 0 至 5000 之间的整数。', index];
    }
    const problem = channelWindowProblem(item);
    if (problem) return [problem[0], prefix + problem[1], index];
    if (item.file && (channelItemRestricted(item) || item.filter) && [channel.backup_file, channel.end_file].some(name => name?.toLowerCase() === item.file.toLowerCase())) {
      return ['[aria-label="频道素材"]', prefix + '绑定滤镜或限制播放的节目不能兼作常驻备用图或片尾图。', index];
    }
  }
  if (channel.playlist?.every(item => item.disabled) && channel.playlist.length) return ['.channel-playlist input', '播放列表需要至少一个启用的节目。', 0];
  if (channel.end_action === 'image' && !channel.end_file) return ['[aria-label="频道素材"]', '请选择或上传片尾图。', 0, 'end_file'];
  if (channel.end_action === 'source') {
    const problem = channelSourceProblem(source, channel.end_source, channel.end_filter, 'end_source', 'end_filter');
    if (problem) return [problem[0], '片尾 · ' + problem[1], 0, 'end_source'];
  }
  if (channel.clock === 'wall' && !channel.start_at?.trim()) return ['[data-field=start_at]', '请填写带时区的开播时间。'];
  if (channel.clock === 'viewer' && source) {
    const conflict = viewerConflict(source);
    if (conflict) return ['[data-field=clock]', '独立点播与' + conflict + '冲突。请改用共享进度，或移除相关配置。'];
  }
  if (channel.video_mode === 'copy') {
    const conflict = copyModeConflict(channel);
    if (conflict) return ['[data-field=video_mode]', conflict];
    return;
  }
  if (channel.width % 2 || channel.height % 2) return ['[data-field=' + (channel.width % 2 ? 'width' : 'height') + ']', '画面宽高都需要是偶数。'];
  if (channel.width * channel.height * channel.fps > 3840 * 2160 * 15) return ['[data-field=fps]', '像素率超过 4K × 15 fps，请降低帧率或分辨率。'];
}

function validateChannelDrafts() {
  for (const [index, source] of config.sources.entries()) {
    if (!source.virtual_source) continue;
    const problem = channelProblem(source.virtual_source, source);
    if (!problem) continue;
    if (['[data-field=start_at]', '[data-field=clock]', '[data-field=end_action]'].includes(problem[0])) {
      navigate('source', index, 'program');
    } else if (problem[2] !== undefined && (source.virtual_source.playlist?.length || problem[3])) {
      openChannelItem(index, problem[2], problem[3]);
    } else if (screen !== 'source' || index !== sourceIndex || tab !== 'input') navigate('source', index);
    message((source.id || '直播频道') + ' · ' + problem[1], 'error');
    const input = page.querySelector(problem[0]);
    if (input?.closest('details')) input.closest('details').open = true;
    input?.focus();
    return false;
  }
  return true;
}

function renderChannel(source) {
  if (tab === 'program') return renderChannelProgram(source);
  if (tab === 'monitor') return renderChannelMonitor(source);
  if (tab === 'advanced') {
    const clock = source.virtual_source.clock;
    const options = panel('按需启动与重试', clock === 'viewer' ? '每次点播独占一份播放资源，连接结束后释放。历史索引、录像与拼接需要共享进度。' :
      clock === 'shared' ? '最后一个订阅者离开后按空闲等待时间释放。素材不可用时按间隔退避重试。' :
      '最后一个订阅者离开后立即释放媒体资源。素材不可用时按间隔退避重试。');
    if (clock === 'shared') options.append(numberField(source, 'idle_timeout_seconds', '空闲等待（秒）', 1, 3600));
    options.append(numberField(source.reconnect, 'min_seconds', '首次重试间隔（秒）', 1, 3600),
      numberField(source.reconnect, 'max_seconds', '最长重试间隔（秒）', 1, 3600)
    );
    renderQueue(source);
    return;
  }
  if (tab === 'check') return renderChannelCheck(source);
  const controller = new AbortController();
  const channel = source.virtual_source;
  const layout = element('div', 'channel-content');
  const grid = panel('频道参数', '', null, layout);
  const id = sourceIdField(source);
  id.classList.add('wide');
  const copy = channel.video_mode === 'copy';
  const copyCodec = element('p', 'wide description');
  const showCopyCodec = () => { copyCodec.textContent = '素材编码 · ' + channelCodecName(channel); };
  grid.append(id);
  if (!channel.signal) grid.append(channelVideoMode(channel, controller.signal));
  if (copy) {
    grid.append(copyCodec, channelCopyAudio(channel, controller.signal),
      element('p', 'wide description', '支持完整的 H.264 或 H.265 视频。要求逐行扫描、8 位 4:2:0、无旋转、无 B 帧、整数恒帧率，以 IDR 帧开头。H.265 或 G.711 需要 MKV，开播前检查整段码流。'));
    showCopyCodec();
    if (channel.width || channel.height || channel.fps) {
      const spec = [channel.width && '宽 ' + channel.width, channel.height && '高 ' + channel.height, channel.fps && channel.fps + ' fps'].filter(Boolean);
      grid.append(element('p', 'wide description', '素材须匹配配置 · ' + spec.join(' · ')), button('沿用素材规格', () => {
        for (const key of ['width','height','fps']) delete channel[key];
        changed();
        render();
      }));
    }
  } else grid.append(...channelEncodingFields(channel));
  if (channel.clock === 'shared') grid.append(numberField(source, 'idle_timeout_seconds', '空闲释放（秒）', 1, 3600));
  if (!copy && !channel.playlist?.length && !channel.signal) {
    const trim = channelTrimFields(channel);
    trim[1].addEventListener('change', () => {
      if (!channelCanPersistProgress(channel)) delete channel.persist_progress;
    });
    grid.append(...trim);
  }
  if (channel.signal) {
    const fit = grid.querySelector('[data-field=fit]');
    fit.closest('label').remove();
    grid.querySelector('[data-field=audio]').closest('label').classList.add('wide');
  }
  const cost = element('p', 'channel-cost');
  grid.parentElement.append(cost);
  const media = element('section', 'panel channel-media');
  layout.append(media);
  page.append(layout);
  if (channel.signal) renderChannelSignal(media, channel, true);
  else if (channel.playlist?.length) {
    media.append(element('h2', '', '频道节目'), element('p', 'channel-placed', channelPlaylistSummary(channel)),
      button('编辑播放列表', () => navigate('source', sourceIndex, 'program')));
  } else renderChannelPicker(media, channel, controller.signal, {
    timed: channel.end_action !== 'loop', onlyVideo:copy,
    onSelect(item) {
      if (!channelCanPersistProgress(channel)) delete channel.persist_progress;
      if (copy) { showCopyCodec(); return; }
      const start = grid.querySelector('[data-field=start_ms]');
      start.disabled = item.kind === 'image';
      start.value = channel.start_ms || 0;
      grid.querySelector('[data-field=duration_ms]').value = channel.duration_ms || 0;
    }
  });
  const actions = row(element('span', '', outputCount(source) + ' 个直接输出'),
    row(button('配置 RTSP', () => navigate('source', sourceIndex, 'outputs')),
      button('配置 GB28181', () => navigate('source', sourceIndex, 'targets')),
      button('检查与应用', () => navigate('source', sourceIndex, 'check'), 'primary')));
  actions.classList.add('channel-actions');
  page.append(actions);
  // Retain the same live reader when switching between content and monitor.
  if (gatewayRunning) renderChannelLive(source, page, controller.signal);
  const refreshLive = refreshChannelState;
  refreshChannelState = () => {
    const problem = channel.file || channel.playlist?.length || channel.signal ? channelProblem(channel, source) : null;
    cost.classList.toggle('danger', Boolean(problem));
    if (problem) cost.textContent = problem[1];
    else {
      const scope = channel.clock === 'viewer' ? '每次点播独占播放资源。' : '按需启动，多输出共享。';
      const audio = channel.audio === 'mute' ? '静音。' : '8 kHz 单声道，缺少音轨时发送静音包。';
      const fit = channel.signal ? '按输出尺寸生成。' : channel.fit === 'cover' ? '等比裁切。' : '等比补边。';
      cost.textContent = copy ? '按素材规格转封装 · ' + channelCodecName(channel) + ' · ' + channelAudioNames[channel.audio] + '。' + scope : channelCodecName(channel) + ' · ' + (channel.width * channel.height * channel.fps / 1e6).toFixed(1) +
        ' 百万像素/秒 · ' + fit + audio + scope;
    }
    refreshLive?.();
  };
  refreshChannelState();
  retainChannelEditor(controller);
}

function retainChannelEditor(controller) {
  closeChannelEditor = reason => {
    controller.abort(reason);
    const source = config?.sources[sourceIndex];
    if (preview?.screen === 'source' && (screen !== 'source' || !['input', 'monitor'].includes(tab) ||
        !source?.virtual_source || source.virtual_source.clock === 'viewer' || source.id !== preview.identity || source.disabled)) stopPreview();
    closeChannelEditor = refreshChannelState = suspendChannelMedia = undefined;
  };
}

function renderChannelCheck(source) {
  const channel = source.virtual_source;
  const item = element('section', 'panel channel-check');
  item.append(row(element('h2', '', '频道检查'), button('编辑内容', () => navigate('source', sourceIndex), 'quiet')));
  item.append(element('p', '', channel.playlist?.length ? channelPlaylistSummary(channel) : channelItemName(channel)), element('p', 'description',
    channel.video_mode === 'copy' ? '原码直传 · 开播前转封装 · ' + channelCodecName(channel) + ' · ' + channelAudioNames[channel.audio] + '。' :
      'FFmpeg 将画面转为 ' + channelCodecName(channel) + ' · ' + channel.width + ' × ' + channel.height + ' · ' + channel.fps + ' fps · ' + channel.bitrate_kbps + ' kbit/s。'));
  if (channel.clock === 'viewer') item.append(element('p', 'description', '每次点播从头开始。仅支持直连 GB 和 RTSP 拉流，每个观众独占一份播放资源。'));
  page.append(item);
  const outputs = element('section', 'panel channel-check');
  outputs.append(element('h2', '', '直接输出'));
  for (const [key, name, entries] of [['outputs', 'RTSP', source.rtsp_outputs], ['targets', 'GB28181', source.targets],
      ['srt', 'SRT', source.srt_outputs], ['whip', 'WHIP', source.whip_outputs]]) {
    if (channel.clock === 'viewer' && !entries.length && ['srt', 'whip'].includes(key)) continue;
    const edit = button('配置', () => navigate('source', sourceIndex, key), 'quiet');
    edit.setAttribute('aria-label', '配置 ' + name);
    const count = entries.filter(entry => !entry.disabled).length;
    outputs.append(row(element('strong', '', name), row(element('span', '', entries.length ? count + ' / ' + entries.length + ' 已启用' : '未配置'), edit)));
  }
  page.append(outputs);
  const actions = row(element('small', '', channel.video_mode === 'copy'
    ? '试运行检查配置和运行依赖。开播前另校验原码时间戳和音轨。'
    : '试运行检查配置和运行依赖。频道素材在开播前读取。'),
    row(button('试运行', () => action('trial')), button(gatewayRunning ? '保存并应用' : '保存配置', () => action('save', gatewayRunning), 'primary')));
  actions.classList.add('channel-actions');
  page.append(actions);
}

function renderChannelPicker(host, channel, signal, options = {}) {
  const {key = 'file', titleText = '频道素材', onlyImage = false, onlyVideo = false, videoOnly = onlyVideo, onSelect} = options;
  const currentFile = () => channel[key];
  let catalog;
  let busy = false;
  let mediaRequest;
  let objectURL;
  let media;
  const status = element('p', 'description');
  status.setAttribute('role', 'status');
  const picker = element('select');
  picker.setAttribute('aria-label', '频道素材');
  const kind = element('select');
  kind.setAttribute('aria-label', '频道素材类型');
  kind.add(new Option('视频素材', 'video'));
  kind.add(new Option('图片素材', 'image'));
  kind.value = onlyImage ? 'image' : videoOnly ? 'video' : currentFile() ? channelVideoFile(currentFile()) ? 'video' : 'image' : channelSourceKinds.get(channel) || 'video';
  kind.hidden = onlyImage || videoOnly;
  const uploadInput = element('input');
  uploadInput.type = 'file';
  uploadInput.setAttribute('aria-label', '上传频道素材');
  const filePicker = assetFilePicker(uploadInput);
  const placed = element('p', 'channel-placed');
  const display = element('div', 'channel-media-surface');
  display.setAttribute('aria-label', '素材预览');
  const empty = element('p', 'description', '预览本地素材');
  display.append(empty);
  const choose = button('选用素材', () => run(async () => {
    const candidate = picker.value;
    const item = catalog.items.find(entry => entry.file === candidate);
    const checked = item?.kind === 'video' ? await probeDirectorAsset(candidate, signal) : item;
    if (!checked?.validated || candidate !== checked.file) throw new Error('素材未通过校验。');
    apply(checked);
  }));
  const play = button('预览所选', () => showMedia(picker.value), 'quiet');
  const upload = button('上传并选用', () => run(async () => {
    const file = uploadInput.files[0];
    if (!file) return;
    const selected = await transfer.send(file, kind.value);
    if (!selected || signal.aborted) return;
    if (!catalog) await load();
    if (!catalog.items.some(item => item.file === selected.file)) catalog.items.push(selected);
    apply(selected);
    uploadInput.value = '';
  }));
  const reload = button('刷新素材', () => run(async () => {
    clearAssetCache();
    await load();
  }), 'quiet');
  const browse = button('打开素材库', () => openAssetLibrary(currentFile()), 'quiet');
  browse.hidden = Boolean(options.detached);
  const cancel = button('关闭素材预览', () => releaseMedia(), 'quiet');
  cancel.hidden = true;
  const controls = row(choose, play, cancel);
  const fileTools = row(filePicker.label, upload);
  fileTools.classList.add('channel-upload', 'asset-file-tools');
  const transfer = assetUploadControl(signal, status, upload);
  const title = element('h2', '', titleText);
  host.append(row(title, browse), display, placed, kind, picker, controls);
  if (options.previewTools) host.append(options.previewTools);
  host.append(fileTools, transfer.controls, row(status, reload));

  function sync() {
    const selected = catalog?.items?.find(item => item.file === picker.value && item.kind === kind.value);
    kind.disabled = busy || kind.hidden;
    picker.disabled = busy || picker.options.length <= 1;
    choose.disabled = busy || !selected || selected.file === currentFile() || selected.kind === 'video' && !catalog.video_probe_available;
    play.disabled = busy || !selected;
    reload.disabled = busy;
    uploadInput.disabled = busy || !catalog?.import_enabled || kind.value === 'video' && !catalog.video_probe_available;
    upload.disabled = uploadInput.disabled || !uploadInput.files.length;
    filePicker.sync();
    placed.textContent = currentFile() ? '频道草稿 · ' + currentFile() : '频道尚未选用素材';
    options.onClipFile?.(selected && selected.file === currentFile() ? selected.file : '');
    if (!mediaRequest) empty.textContent = idlePreviewText();
  }

  function idlePreviewText() {
    return options.onVideoPreview && picker.value === currentFile() && channelVideoFile(currentFile()) ?
      '预览已选视频，标记需要播放的片段' : '预览本地素材';
  }

  function fill(selected = currentFile()) {
    const matches = (catalog?.items || []).filter(item => item.kind === kind.value && (item.validated || item.probe_required));
    picker.replaceChildren(new Option(matches.length ? '从受控目录选择…' : '目录里没有可用素材', ''));
    for (const item of matches) picker.add(new Option(item.file + (item.width ? ' · ' + item.width + '×' + item.height : ''), item.file));
    if (matches.some(item => item.file === selected)) picker.value = selected;
    uploadInput.accept = assetExtensions[kind.value].map(ext => '.' + ext).join(',');
    status.textContent = !catalog?.available ? '素材目录不可用，请检查 STREAMBRIDGE_ASSETS 和目录权限。' :
      kind.value === 'video' && !catalog.video_probe_available ? '安装 FFprobe 后可检查并选用视频。' :
      catalog.truncated ? '目录已达扫描上限。' : '受控目录 · ' + uploadInput.accept.replaceAll(',', '、');
    sync();
  }

  async function run(task) {
    if (busy || signal.aborted) return;
    busy = true;
    host.setAttribute('aria-busy', 'true');
    status.classList.remove('danger');
    sync();
    try { await task(); }
    catch (error) {
      if (!signal.aborted) {
        status.textContent = error.message || '操作失败，请重试。';
        status.classList.add('danger');
      }
    } finally {
      busy = false;
      host.removeAttribute('aria-busy');
      if (!signal.aborted) sync();
    }
  }

  function apply(item) {
    if (signal.aborted) return;
    if (onlyVideo) channel.video_codec = checkCopyAsset(channel, item).codec;
    releaseMedia();
    channel[key] = item.file;
    if (item.kind === 'image' && key === 'file') {
      delete channel.start_ms;
      delete channel.speed_pct;
      delete channel.volume_pct;
      if (options.timed && !channel.duration_ms) channel.duration_ms = 5000;
    }
    if (!options.detached) changed();
    onSelect?.(item);
    fill(item.file);
    status.textContent = '已选用 · ' + (item.kind === 'video' ? videoAssetDescription(item) : item.width + '×' + item.height) + '。保存后生效。';
    if (item.kind === 'image') showMedia(item.file);
  }

  function releaseMedia() {
    mediaRequest?.abort();
    mediaRequest = undefined;
    if (media) {
      if (media.tagName === 'VIDEO') media.pause();
      media.removeAttribute('src');
      if (media.tagName === 'VIDEO') media.load();
      media.remove();
      media = undefined;
    }
    if (objectURL) URL.revokeObjectURL(objectURL);
    objectURL = undefined;
    cancel.hidden = true;
    empty.hidden = false;
    empty.textContent = idlePreviewText();
  }

  async function showMedia(file) {
    releaseMedia();
    if (!file || signal.aborted || document.hidden) return;
    const request = new AbortController();
    mediaRequest = request;
    cancel.hidden = false;
    empty.textContent = '正在读取素材预览…';
    const video = channelVideoFile(file);
    try {
      const url = await assetPreviewURL(file, video, request.signal);
      if (request.signal.aborted) return URL.revokeObjectURL(url);
      objectURL = url;
      media = element(video ? 'video' : 'img');
      if (video) {
        media.controls = true;
        media.playsInline = true;
        media.preload = 'metadata';
        media.setAttribute('aria-label', '频道本地视频预览');
      } else media.alt = '频道图片预览';
      media.onerror = () => {
        if (request.signal.aborted) return;
        releaseMedia();
        empty.textContent = '浏览器无法解码此素材，可应用后检查频道直播。';
      };
      media.src = url;
      empty.hidden = true;
      display.append(media);
      if (file === currentFile() && (options.onAssetPreview || video && options.onVideoPreview)) {
        const metadata = video ? probeDirectorAsset(file, request.signal) : Promise.resolve(catalog?.items.find(item => item.file === file));
        options.onAssetPreview?.(media, request.signal, display, metadata);
        if (video) options.onVideoPreview?.(media, request.signal, metadata);
      }
    } catch (error) {
      if (!request.signal.aborted) {
        releaseMedia();
        empty.textContent = error.message || '素材预览失败。';
      }
    }
  }

  async function load() {
    catalog = await loadDirectorAssets(signal);
    catalog.items ||= [];
    fill();
    if (picker.value && kind.value === 'image') showMedia(picker.value);
  }
  kind.onchange = () => {
    releaseMedia();
    uploadInput.value = '';
    channelSourceKinds.set(channel, kind.value);
    fill();
  };
  picker.onchange = () => {
    releaseMedia();
    sync();
    if (kind.value === 'image') showMedia(picker.value);
  };
  uploadInput.onchange = sync;
  signal.addEventListener('abort', releaseMedia, {once: true});
  if (options.detached) document.addEventListener('visibilitychange', () => {
    if (document.hidden) releaseMedia();
  }, {signal});
  else suspendChannelMedia = releaseMedia;
  run(load);
}
