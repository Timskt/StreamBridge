'use strict';

// All selection and undo state belongs to the current editable document.
// It expires with that document and is never serialized into a channel.
const channelSelections = new WeakMap();

function channelSelection(channel) {
  if (!channelSelections.has(channel)) channelSelections.set(channel, {index:0, still:'', undo:[]});
  const state = channelSelections.get(channel);
  state.index = Math.min(state.index, Math.max(0, (channel.playlist?.length || 1) - 1));
  if (channel.end_action !== 'image' && state.still === 'end_file') state.still = '';
  if (channel.end_action !== 'source' && state.still === 'end_source') state.still = '';
  return state;
}

function openChannelItem(index, item, still = '') {
  const channel = config.sources[index].virtual_source;
  const state = channelSelection(channel);
  state.index = item;
  state.still = still;
  navigate('source', index, still || channel.playlist?.length ? 'program' : 'input');
  const heading = page.querySelector('.channel-media h2');
  if (heading) {
    heading.tabIndex = -1;
    heading.focus();
  }
}

function channelTrimFields(item) {
  if (Object.hasOwn(item, 'source')) {
    return [field(item, 'duration_ms', '直播时长（毫秒）', {min:1, max:600000, wide:true, hint:'按实时速度播放，至少一帧，最长 10 分钟。'})];
  }
  const start = numberField(item, 'start_ms', '入点（毫秒）', 0, 599999);
  const duration = numberField(item, 'duration_ms', '时长（毫秒）', 0, 600000, '视频填 0 播至片尾。');
  start.querySelector('input').disabled = Boolean(item.file && !channelVideoFile(item.file));
  return [start, duration];
}

function renderChannelClip(item, commit, editorSignal) {
  const panel = element('section', 'channel-clip');
  panel.setAttribute('aria-label', '视频选段');
  panel.hidden = true;
  let refresh = () => {}, seek;
  const strip = assetStoryboardControl(editorSignal, {
    read:() => ({start:item.start_ms || 0, length:item.duration_ms || 0}),
    write:commit,
    seek:position => seek?.(position)
  });
  const tools = document.createDocumentFragment();
  tools.append(strip.trigger, strip.panel, panel);

  // One listener group per existing local video preview. Every reader and
  // timer ends when the picker releases that preview or the editor closes.
  function attach(video, signal, metadata) {
    panel.hidden = false;
    const title = element('h3', '', '视频选段');
    const range = element('input');
    range.type = 'range';
    range.min = '0';
    range.step = '1';
    range.setAttribute('aria-label', '原片播放头');
    const ruler = element('div', 'channel-clip-ruler');
    ruler.append(range);
    const timing = element('div', 'channel-clip-times');
    const location = element('span');
    const interval = element('span');
    timing.append(location, interval);
    const help = element('p', 'description');
    help.setAttribute('role', 'status');
    help.textContent = '正在检查视频时长…';
    const inPoint = button('设为入点', () => {
      const start = cursor();
      commit(start, item.duration_ms ? end() - start : 0);
    });
    const outPoint = button('设为出点', () => commit(item.start_ms || 0, cursor() - (item.start_ms || 0)));
    const toEnd = button('播至片尾', () => {
      commit(item.start_ms || 0, 0);
      range.focus({preventScroll:true});
    }, 'quiet');
    const play = button('试听选段', audition, 'primary');
    const actions = row(inPoint, outPoint, toEnd, play);
    panel.replaceChildren(title, ruler, timing, actions, help);
    let length = 0;
    let playback;
    let timer;

    const cursor = () => Math.min(length, Math.round(video.currentTime * 1000));
    const end = () => item.duration_ms ? (item.start_ms || 0) + item.duration_ms : length;

    function sync() {
      const ready = length > 0 && video.readyState >= HTMLMediaElement.HAVE_METADATA;
      const start = item.start_ms || 0;
      const finish = end();
      const position = cursor();
      const valid = ready && Number.isInteger(start) && Number.isInteger(finish) && start >= 0 && finish > start && finish <= length;
      const speed = item.speed_pct || 100;
      range.disabled = !ready;
      range.max = String(length);
      range.value = String(position);
      range.setAttribute('aria-valuetext', channelTimecode(position));
      inPoint.disabled = !ready || !Number.isInteger(finish) || position >= finish || finish > length;
      outPoint.disabled = !ready || !Number.isInteger(start) || start < 0 || position <= start;
      toEnd.disabled = !ready || !item.duration_ms || start < 0 || start >= length;
      play.disabled = !valid || !Number.isInteger(speed) || speed < 50 || speed > 200;
      ruler.style.setProperty('--clip-in', (valid ? 100 * start / length : 0) + '%');
      ruler.style.setProperty('--clip-out', (valid ? 100 * finish / length : 0) + '%');
      location.textContent = '原片 ' + channelTimecode(position) + ' / ' + channelTimecode(length);
      interval.textContent = ready ? '选段 ' + channelTimecode(start) + '–' + channelTimecode(finish) + (item.duration_ms ? '' : '（片尾）') : '';
      if (ready) {
        const message = valid ? '按原片时间选段。试听采用节目速度，使用原片画面和音轨。' : '选段超出原片范围或时长为零，请调整入点或出点。';
        if (help.textContent !== message) help.textContent = message;
        help.classList.toggle('danger', !valid);
      }
    }

    function stop() {
      clearTimeout(timer);
      if (!playback) return;
      const rate = playback.rate;
      playback = undefined;
      video.pause();
      video.playbackRate = rate;
      play.textContent = '试听选段';
    }

    function watchEnd() {
      clearTimeout(timer);
      if (!playback) return;
      const remaining = playback.end - video.currentTime;
      if (remaining <= 0.004 || video.ended) {
        const finish = playback.end;
        stop();
        video.currentTime = finish;
        sync();
      } else if (!video.paused && !video.seeking && video.readyState >= HTMLMediaElement.HAVE_FUTURE_DATA) {
        timer = setTimeout(watchEnd, Math.max(25, remaining * 1000 / video.playbackRate));
      }
    }

    async function audition() {
      if (playback) return stop();
      const start = (item.start_ms || 0) / 1000;
      const finish = Math.min(video.duration, end() / 1000);
      if (!(finish > start)) return;
      const attempt = playback = {rate:video.playbackRate, end:finish};
      try {
        video.currentTime = start;
        video.playbackRate = (item.speed_pct || 100) / 100;
        play.textContent = '暂停试听';
        await video.play();
        if (playback === attempt) watchEnd();
      } catch {
        if (playback !== attempt) return;
        stop();
        help.textContent = '浏览器无法播放选段，可用原片控件重试。';
      }
    }

    seek = position => {
      if (!Number.isFinite(video.duration)) return;
      stop();
      video.pause();
      video.currentTime = Math.min(position / 1000, video.duration);
      sync();
    };
    range.oninput = () => seek(range.valueAsNumber);
    video.addEventListener('loadedmetadata', sync, {signal});
    video.addEventListener('timeupdate', () => { sync(); watchEnd(); }, {signal});
    video.addEventListener('seeked', () => { sync(); watchEnd(); }, {signal});
    video.addEventListener('playing', watchEnd, {signal});
    video.addEventListener('pause', () => { if (video.paused) stop(); }, {signal});
    video.addEventListener('ended', watchEnd, {signal});
    signal.addEventListener('abort', () => {
      stop();
      panel.hidden = true;
      panel.replaceChildren();
      seek = undefined;
      refresh = () => {};
    }, {once:true});
    refresh = () => {
      stop();
      sync();
    };
    sync();
    metadata.then(asset => {
      if (signal.aborted) return;
      length = Math.round(asset.video_duration_seconds * 1000);
      if (!(length > 0)) throw new Error('无法确定原片时长。');
      sync();
    }).catch(error => {
      if (signal.aborted) return;
      help.classList.add('danger');
      help.textContent = error.message || '无法确定原片时长，仍可用毫秒数编辑。';
    });
  }

  return {panel:tools, attach, select:strip.setFile, refresh() { refresh(); strip.refresh(); }};
}

function channelCropDimensions(asset) {
  if (!(asset?.width > 0 && asset?.height > 0)) return;
  return asset.video_rotation % 180 ? [asset.height, asset.width] : [asset.width, asset.height];
}

function showChannelCrop(item, media, signal, surface, metadata, updateDimensions = () => {}) {
  const box = element('div', 'channel-crop-box');
  box.hidden = true;
  box.setAttribute('aria-hidden', 'true');
  surface.append(box);
  const video = media.tagName === 'VIDEO';
  let size;
  function sync() {
    const crop = item.crop;
    if (!video) media.classList.toggle('channel-stored-orientation', !!crop);
    const ready = video ? media.videoWidth > 0 : media.complete && media.naturalWidth > 0;
    box.hidden = !crop || !size || !ready || !!channelCropProblem(crop, ...size);
    if (box.hidden) return;
    const width = video ? media.videoWidth : size[0];
    const height = video ? media.videoHeight : size[1];
    const scale = Math.min(media.clientWidth / width, media.clientHeight / height);
    const frameWidth = width * scale;
    const frameHeight = height * scale;
    const offsetX = media.offsetLeft + (media.clientWidth - frameWidth) / 2;
    const offsetY = media.offsetTop + (media.clientHeight - frameHeight) / 2;
    const x = frameWidth / size[0];
    const y = frameHeight / size[1];
    Object.assign(box.style, {
      left:offsetX + (crop.x || 0) * x + 'px', top:offsetY + (crop.y || 0) * y + 'px',
      width:crop.width * x + 'px', height:crop.height * y + 'px'
    });
  }
  const observer = new ResizeObserver(sync);
  observer.observe(media);
  media.addEventListener(video ? 'loadedmetadata' : 'load', sync, {signal});
  if (video) media.addEventListener('resize', sync, {signal});
  signal.addEventListener('abort', () => { observer.disconnect(); box.remove(); }, {once:true});
  metadata.then(asset => {
    if (signal.aborted) return;
    size = channelCropDimensions(asset);
    updateDimensions(size);
    sync();
  }, () => {});
  return sync;
}

function renderChannelCrop(item, remember, updateList) {
  const panel = element('section', 'channel-crop');
  panel.setAttribute('aria-label', '画面裁剪');
  const fields = element('div', 'grid channel-crop-fields');
  const status = element('p', 'description');
  status.setAttribute('role', 'status');
  let size;
  let position = () => {};
  const enabled = toggle('启用画面裁剪', !!item.crop, active => {
    remember();
    if (active) {
      const width = Math.min(size?.[0] || 160, 4096);
      const height = Math.min(size?.[1] || 90, 4096);
      item.crop = {width:Math.max(1, Math.floor(width * .75)), height:Math.max(1, Math.floor(height * .75))};
      item.crop.x = Math.floor((width - item.crop.width) / 2);
      item.crop.y = Math.floor((height - item.crop.height) / 2);
    } else delete item.crop;
    showFields();
    updateList();
  });
  enabled.querySelector('input').dataset.field = 'crop';
  panel.append(row(element('h3', '', '画面裁剪'), enabled), fields, status);

  function feedback() {
    const crop = item.crop;
    const problem = channelCropProblem(crop, ...(size || []));
    status.classList.toggle('danger', !!problem);
    status.textContent = problem?.[1] || (!crop ? '保留原片画面。' :
      (size ? '源画面 ' + size.join(' × ') + ' 像素。' : '预览所选素材可核对原片尺寸。') +
      ' 裁剪从左上角计，先裁剪，再应用节目旋转和镜像。');
    position();
  }

  function showFields() {
    fields.hidden = !item.crop;
    fields.replaceChildren();
    if (item.crop) {
      for (const [key, label, min, max] of [
        ['x', '左边距（px）', 0, 4095], ['y', '上边距（px）', 0, 4095],
        ['width', '宽度（px）', 1, 4096], ['height', '高度（px）', 1, 4096]
      ]) {
        const wrapper = field(item.crop, key, label, {min, max, initial:min});
        const input = wrapper.querySelector('input');
        input.dataset.field = 'crop_' + key;
        const change = input.oninput;
        let recorded = false;
        input.onblur = () => {
          if (input.value === '') input.value = item.crop[key] ?? min;
          recorded = false;
        };
        input.oninput = () => {
          if (input.value === '') return;
          if (!recorded) {
            remember();
            recorded = true;
          }
          change();
          feedback();
          updateList();
        };
        fields.append(wrapper);
      }
    }
    feedback();
  }

  showFields();
  return {
    panel,
    select(asset) {
      size = channelCropDimensions(asset);
      feedback();
    },
    attach(media, signal, surface, metadata) {
      position = showChannelCrop(item, media, signal, surface, metadata, dimensions => {
        size = dimensions;
        feedback();
      });
      signal.addEventListener('abort', () => { position = () => {}; }, {once:true});
    }
  };
}

function channelItemHasWindow(item) {
  return Boolean(item.valid_from || item.valid_until || item.schedule);
}

function channelItemRestricted(item) {
  return channelItemHasWindow(item) || Boolean(item.rate_limit || item.condition);
}

function channelTimeString(value) {
  const time = new Date(value);
  if (!value || !Number.isFinite(time.getTime())) return '';
  return time.toLocaleString('zh-CN', {hour12:false, timeZoneName:'short'});
}

function channelWindowProblem(item) {
  const time = /^(\d{4}-\d{2}-\d{2})T(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.(\d{1,9}))?(?:Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$/;
  const valid = value => !value || (time.test(value) && value.slice(0, 4) >= '1970' &&
    validLocalDate(value.slice(0, 10)) && Number.isFinite(Date.parse(value)));
  if (!valid(item.valid_from)) return ['[data-field=valid_from]', '开始时间须包含日期、秒和时区。'];
  if (!valid(item.valid_until)) return ['[data-field=valid_until]', '截止时间须包含日期、秒和时区。'];
  if (item.valid_from && item.valid_until) {
    const delta = Date.parse(item.valid_until) - Date.parse(item.valid_from);
    const fraction = value => (time.exec(value)[2] || '').padEnd(9, '0');
    if (delta < 0 || delta === 0 && fraction(item.valid_until) <= fraction(item.valid_from)) {
      return ['[data-field=valid_until]', '截止时间须晚于开始时间。'];
    }
  }
  if (item.schedule && invalidSchedule(item.schedule)) return ['[data-field=time_zone]', '检查日历时段、星期及例外日期。'];
}

function renderChannelItemWindow(item, updateList) {
  const details = element('details', 'channel-window');
  let configured = channelItemHasWindow(item);
  details.open = configured;
  const label = element('summary');
  const calendar = element('div', 'grid channel-calendar');
  function sync() {
    const active = channelItemHasWindow(item);
    if (active !== configured) {
      configured = active;
      label.textContent = '播放时段' + (active ? ' · 已设置' : '');
      updateList();
    }
    changed();
  }
  function bound(key, title, hint) {
    const picker = element('label');
    const local = element('input');
    local.type = 'datetime-local';
    local.step = '1';
    const utc = field(item, key, title, {placeholder:'2030-01-01T09:00:00+08:00', notify() {
      item[key] = item[key].trim();
      if (!item[key]) delete item[key];
      local.value = localTime(new Date(item[key]));
      sync();
    }});
    function localTime(time) {
      if (!Number.isFinite(time.getTime())) return '';
      return new Date(time.getTime() - time.getTimezoneOffset() * 60000).toISOString().slice(0, 19);
    }
    local.onchange = () => {
      const time = new Date(local.value);
      // Keep the original offset and fractional seconds until the picker is
      // edited. Leave skipped local times invalid instead of shifting by DST.
      if (!local.value) delete item[key];
      else if (localTime(time).startsWith(local.value)) item[key] = time.toISOString().replace('.000Z', 'Z');
      else item[key] = local.value;
      utc.querySelector('input').value = item[key] || '';
      sync();
    };
    local.value = localTime(new Date(item[key]));
    picker.append(element('span', '', title), local, element('small', '', hint));
    return [picker, utc];
  }
  function renderCalendar() {
    calendar.replaceChildren();
    calendar.hidden = !item.schedule;
    if (item.schedule) scheduleFields(calendar, item.schedule, undefined, sync);
  }
  const useSchedule = toggle('按日历重复', Boolean(item.schedule), checked => {
    if (checked) item.schedule = newSchedule();
    else delete item.schedule;
    renderCalendar();
    sync();
  }, false);
  const [from, rawFrom] = bound('valid_from', '开始播放（含）', '留空表示无开始时间限制。');
  const [until, rawUntil] = bound('valid_until', '截止播放（不含）', '到时切至下一个可播节目。');
  const fields = element('div', 'grid channel-window-fields');
  fields.append(from, until);
  const timezone = Intl.DateTimeFormat().resolvedOptions().timeZone;
  const raw = element('div', 'grid channel-window-fields');
  raw.append(rawFrom, rawUntil);
  const precise = element('details', 'channel-date-precision');
  precise.append(element('summary', '', '指定时区偏移（RFC 3339）'), raw);
  precise.open = from.querySelector('input').type !== 'datetime-local' || Boolean(channelWindowProblem(item));
  if (from.querySelector('input').type !== 'datetime-local') fields.hidden = true;
  details.append(label, element('small', '', '日期时间选择器使用浏览器时区 ' + timezone + '。日期范围与日历重复同时设置时取交集。'),
    fields, precise, useSchedule, calendar);
  renderCalendar();
  label.textContent = '播放时段' + (channelItemHasWindow(item) ? ' · 已设置' : '');
  return details;
}

function renderChannelItemRate(item, remember, updateList) {
  const details = element('details', 'channel-rate');
  const label = element('summary');
  const limits = element('div', 'grid channel-window-fields');
  details.open = Boolean(item.rate_limit);
  function update() {
    label.textContent = '播放频次' + (item.rate_limit ? ' · 已设置' : '');
    changed();
    updateList();
  }
  const enabled = toggle('限制节目开始次数', Boolean(item.rate_limit), checked => {
    remember();
    if (checked) item.rate_limit = {starts:1, window_seconds:60};
    else delete item.rate_limit;
    renderLimits();
    update();
  }, false);
  function renderLimits() {
    limits.replaceChildren();
    limits.hidden = !item.rate_limit;
    if (!item.rate_limit) return;
    limits.append(field(item.rate_limit, 'starts', '最多播放次数', {min:1, max:100, notify:update}),
      field(item.rate_limit, 'window_seconds', '滚动时间窗（秒）', {min:1, max:86400, notify:update}));
  }
  let edited;
  limits.addEventListener('input', event => {
    if (edited !== event.target) remember();
    edited = event.target;
  }, {capture:true});
  limits.addEventListener('focusout', () => { edited = undefined; });
  label.textContent = '播放频次' + (item.rate_limit ? ' · 已设置' : '');
  details.append(label, element('small', '', '从节目首帧开始计次。一个排播位置内连续重复只计一次，达到上限后跳过新的播放。'), enabled, limits);
  renderLimits();
  return details;
}

function renderChannelItemCondition(item, remember, updateList) {
  const details = element('details', 'channel-condition');
  const summary = element('summary');
  const fields = element('div', 'channel-condition-fields');
  const model = {
    get variable() { return item.condition; },
    set variable(value) { item.condition = value; }
  };
  details.open = Boolean(item.condition);
  function draw() {
    summary.textContent = '播放条件' + (item.condition ? ' · 已设置' : '');
    fields.replaceChildren(...(item.condition ? [appearanceConditionEditor(model, edit)] : []));
  }
  function edit(mutate, focus) {
    remember();
    mutate();
    draw();
    changed();
    updateList();
    if (focus) fields.querySelector(focus)?.focus();
  }
  const enabled = toggle('按变量选材', Boolean(item.condition), checked => edit(() => {
    if (checked) item.condition = {key:'business:', operator:'exists'};
    else delete item.condition;
  }, checked ? '[data-field=key]' : ''), false);
  let edited;
  fields.addEventListener('input', event => {
    // Group selects commit on change and already record history via edit.
    if (event.target.dataset.field === 'condition_join') return;
    if (edited !== event.target) remember();
    edited = event.target;
  }, {capture:true});
  fields.addEventListener('focusout', () => { edited = undefined; });
  details.append(summary, element('small', '', '变量满足条件且节目处于播放时段和频次额度内时才可播放。条件失效后切到其他可播节目。'), enabled, fields);
  draw();
  return details;
}

function channelPlaylistSummary(channel) {
  const active = channel.playlist.filter(item => !item.disabled);
  if (active.some(item => item.condition)) return active.length + ' / ' + channel.playlist.length + ' 个节目已启用 · 按可用条件选材';
  if (active.some(channelItemRestricted)) return active.length + ' / ' + channel.playlist.length + ' 个节目已启用 · 按时段或频次选材';
  const known = active.every(item => item.duration_ms > 0);
  const fps = channel.fps || 10;
  const totalFrames = active.reduce((sum, item) => {
    const frames = Math.ceil((item.duration_ms || 0) * fps / (10 * (item.speed_pct || 100)));
    const slots = channel.order === 'weighted' ? item.weight || 1 : 1;
    return sum + frames * (item.repeat || 1) * slots;
  }, 0);
  return active.length + ' / ' + channel.playlist.length + ' 个节目已启用 · ' +
    (known ? '每轮约 ' + Number((totalFrames / fps).toFixed(2)) + ' 秒' : '含播至片尾的素材');
}

async function duplicateProgramChannel(source) {
  if (readOnlyMode || !filterEnabled) return;
  const exists = id => config.sources.some(entry => entry.id === id);
  const prefix = source.id || 'channel';
  let number = 2;
  while (exists(prefix + '-' + number)) number++;
  const cost = source.virtual_source.clock === 'viewer' ? '独立点播时每个观众各占一个播放名额。' :
    '新频道有观众时会额外占用一个播放名额。相同节目和进度可直接为原频道添加多个输出。';
  const id = await actionDialog({
    title:'复制为独立频道', label:'新频道 ID', value:prefix + '-' + number, accept:'创建草稿',
    description:'新频道独立编排，继续引用相同的素材、滤镜和变量。请单独配置输出和录像。' + cost,
    validate(value) {
      if (!/^[a-zA-Z0-9._-]+$/.test(value) || value === '.' || value === '..') return '请用字母、数字、点、下划线或连字符填写频道 ID。';
      if (exists(value)) return '此 ID 已被使用。';
    }
  });
  if (!id || readOnlyMode || !config.sources.includes(source) || exists(id)) return;
  // Copy only the content specification. Output credentials, editor keys,
  // recorder paths and all runtime controls belong to the original source.
  const draft = newSource({id, virtual_source:structuredClone(source.virtual_source), on_demand:true});
  addChannelDraft(draft, 'program', '.channel-playlist [aria-current=true], [data-field=clock]');
  message('已创建「' + id + '」草稿。请配置独立输出，检查通过后再应用。');
}

function channelCanPersistProgress(channel) {
  return (channel.clock === 'resume' || channel.clock === 'advance') && !channel.signal && channel.video_mode !== 'copy' &&
    (!!channel.playlist?.length || channelVideoFile(channel.file) || channel.duration_ms > 0);
}

function renderChannelPlayback(source, host) {
  const channel = source.virtual_source;
  const state = channelSelection(channel);
  const copy = channel.video_mode === 'copy';
  const duplicate = button('复制为独立频道', () => duplicateProgramChannel(source), 'quiet');
  duplicate.hidden = readOnlyMode;
  const grid = panel('播放策略', '', duplicate, host);
  const mixed = channelUsesLiveSource(channel);
  const clocks = {shared:'共享，空闲释放后从头播'};
  if (!mixed || channel.clock === 'viewer') clocks.viewer = '独立点播，每次从头播';
  if (!copy) Object.assign(clocks, {resume:'空闲暂停，下次续播', advance:'空闲期间继续计时', wall:'按开播时间定位'});
  const clock = field(channel, 'clock', '频道进度', {choices:clocks, wide:copy});
  const help = element('p', 'wide description');
  help.setAttribute('role', 'status');
  const progress = toggle('重启后保留进度', !!channel.persist_progress, enabled => {
    if (enabled) channel.persist_progress = true;
    else delete channel.persist_progress;
  });
  progress.classList.add('wide');
  const progressInput = progress.querySelector('input');
  progressInput.dataset.field = 'persist_progress';
  progressInput.setAttribute('aria-describedby', 'channel-progress-storage');
  const progressHelp = element('p', 'wide description');
  progressHelp.id = 'channel-progress-storage';
  const details = {
    shared:'后加入的观众从频道当前进度观看。空闲释放后，下一次点播从头开始。',
    viewer:'每位观众从头观看，独占一个播放实例。仅支持无滤镜的 GB 和 RTSP 拉流。资源不足时拒绝新点播。',
    resume:'无人观看时暂停，释放媒体资源。下次点播接着上次的进度播放。',
    advance:'空闲期间释放媒体资源，继续计算时间。下次点播按已过去的时长定位。',
    wall:'按开播时间定位。例如 09:00 开播，09:10 点播时从第 10 分钟观看。'
  };
  const start = field(channel, 'start_at', '开播时间', {wide:true, placeholder:'2030-01-01T09:00:00+08:00', hint:'RFC 3339 格式，含时区偏移或 Z。'});
  const endings = {loop:'循环播放', stop:'停止频道', image:'显示片尾图', source:'切到直播源'};
  if (!mixed || channel.end_action === 'hold') endings.hold = '保持末帧';
  const end = field(channel, 'end_action', '播放结束', {choices:endings});
  const ending = button('编辑片尾图', () => openChannelItem(sourceIndex, state.index, 'end_file'));
  const liveEnd = button('编辑片尾直播', () => openChannelItem(sourceIndex, state.index, 'end_source'));
  const backup = button('编辑备用图', () => openChannelItem(sourceIndex, state.index, 'backup_file'));
  function update() {
    progress.hidden = progressHelp.hidden = !channelCanPersistProgress(channel);
    progressInput.checked = !!channel.persist_progress;
    progressHelp.textContent = channel.clock === 'resume' ? '重启后从上次记录的下一帧继续。' : '重启后按开播以来的时间定位，包含关机时间。';
    progressHelp.textContent += '每 30 秒和正常退出时保存。更改节目配置后重新计时。';
    start.hidden = channel.clock !== 'wall';
    start.querySelector('input').required = !start.hidden;
    ending.hidden = channel.end_action !== 'image';
    liveEnd.hidden = channel.end_action !== 'source';
    const conflict = channel.clock === 'viewer' && (channelUsesLiveSource(channel) ? '直播节目或片尾直播' : viewerConflict(source));
    help.classList.toggle('danger', !!conflict);
    help.textContent = conflict ? '独立点播与' + conflict + '冲突。请改用共享进度，或移除相关配置。' : details[channel.clock];
  }
  clock.addEventListener('change', () => {
    if (channel.clock !== 'wall') {
      delete channel.start_at;
      start.querySelector('input').value = '';
    }
    if (!channelCanPersistProgress(channel)) delete channel.persist_progress;
    update();
  });
  end.addEventListener('change', () => {
    state.still = channel.end_action === 'image' ? 'end_file' : channel.end_action === 'source' ? 'end_source' : '';
    if (state.still !== 'end_file') delete channel.end_file;
    if (state.still !== 'end_source') {
      delete channel.end_source;
      delete channel.end_filter;
    }
    if (channel.file && !channelVideoFile(channel.file) && channel.end_action !== 'loop' && !channel.duration_ms) {
      channel.duration_ms = 5000;
    }
    render();
    page.querySelector('[data-field=end_action]')?.focus({preventScroll:true});
  });
  if (channel.signal) grid.append(clock, start, help);
  else if (copy) grid.append(clock, help);
  else grid.append(clock, end, start, help, progress, progressHelp, ending, liveEnd, backup);
  update();
  return update;
}

function renderChannelInput(host, owner, item, title, updateList) {
  const ending = item === owner.virtual_source;
  const sourceKey = ending ? 'end_source' : 'source';
  const filterKey = ending ? 'end_filter' : 'filter';
  const inputs = config.sources.filter(source => channelInputAvailable(source, owner));
  const choices = Object.create(null);
  choices[''] = inputs.length ? '选择来源' : '请先启用可用的直播来源';
  for (const input of inputs) choices[input.id] = (input.composite ? '拼接 · ' : '摄像机 · ') + input.id;
  if (item[sourceKey] && !Object.hasOwn(choices, item[sourceKey])) choices[item[sourceKey]] = '不可用 · ' + item[sourceKey];
  const choose = field(item, sourceKey, '直播来源', {choices, required:true});
  const templates = element('div', 'channel-input-template');
  const notice = element('p', 'description');
  notice.setAttribute('role', 'status');
  function refresh() {
    const input = inputs.find(entry => entry.id === item[sourceKey]);
    const protectedInput = channelInputProtected(input);
    const limited = channelInputFiltersLimited(input, owner);
    const options = Object.create(null);
    options[''] = protectedInput ? limited ? '编码预算与常驻保护冲突' : '选择常驻保护模板' :
      input?.composite ? '直接使用拼接画面' : '使用来源原画';
    for (const filter of config.filters) {
      if (!limited && (!protectedInput || channelPersistentMask(filter))) options[filter.id] = filter.id;
    }
    if (item[filterKey] && !Object.hasOwn(options, item[filterKey])) options[item[filterKey]] = '不可用 · ' + item[filterKey];
    const template = field(item, filterKey, '输入滤镜', {choices:options, required:protectedInput});
    const select = template.querySelector('select');
    select.disabled = !input || (limited && !protectedInput && !item[filterKey]);
    templates.replaceChildren(template);
    function feedback() {
      const problem = channelSourceProblem(owner, item[sourceKey], item[filterKey]);
      notice.classList.toggle('danger', !!problem);
      notice.textContent = problem?.[1] || (item[filterKey] ? '共享模板处理分支。模板不可用时停止输出此画面。' : '复用来源的实时画面。') +
        (ending ? ' 节目结束后保持直播，直至手动切回节目。' : ' 到达设定时长后切到下一项。');
    }
    select.onchange = () => { feedback(); updateList(); };
    feedback();
  }
  choose.addEventListener('change', () => {
    // Changing a source must not silently apply its predecessor's mask.
    delete item[filterKey];
    refresh();
    updateList();
  });
  host.append(element('h2', '', title), choose, templates, notice);
  refresh();
}

function fileProgramFilterProblem(template) {
  if (!template || template.appearance || template.scenes?.length || template.director_scenes?.length ||
      template.output_motions?.length || template.motion || template.enhancement) return '请选择无场景、运镜或自动画质增强的常驻模板。';
  for (const layer of template.layers || []) {
    if (layer.disabled) continue;
    if (layer.appearance || layer.type === 'video' || (layer.type === 'widget' && (layer.widget?.kind !== 'qr' || layer.widget?.variable))) {
      return '节目模板不能包含视频插播、动态组件或出现规则。';
    }
  }
  return '';
}

const fileProgramPattern = /\{\{program\.([A-Za-z][A-Za-z0-9_]{0,31})\}\}/g;

function fileProgramVariables(template) {
  const keys = new Set();
  for (const layer of template?.layers || []) {
    if (layer.disabled || layer.type !== 'text') continue;
    for (const match of (layer.text || '').matchAll(fileProgramPattern)) keys.add(match[1]);
  }
  return [...keys];
}

function renderFileProgramFilter(item, channel, remember, updateList) {
  const host = element('div', 'wide channel-item-effects');
  const choices = Object.assign(Object.create(null), {'':'保持原素材'});
  for (const template of config.filters || []) {
    if (!fileProgramFilterProblem(template)) choices[template.id] = template.id;
  }
  if (item.filter && !Object.hasOwn(choices, item.filter)) choices[item.filter] = '不可用 · ' + item.filter;
  const choice = field(item, 'filter', '节目滤镜', {choices, wide:true});
  const select = choice.querySelector('select');
  const variables = element('div', 'grid');
  const notice = element('p', 'description');
  const findTemplate = () => (config.filters || []).find(value => value.id === item.filter);
  const clearUnused = keys => {
    const next = Object.fromEntries(Object.entries(item.variables || {}).filter(([key]) => keys.includes(key)));
    if (Object.keys(next).length) item.variables = next;
    else delete item.variables;
  };
  const tidy = button('清理未使用的变量', () => {
    remember();
    clearUnused(fileProgramVariables(findTemplate()));
    changed();
    drawVariables();
    select.focus();
  }, 'quiet');
  function drawVariables() {
    const template = findTemplate();
    const current = Object.assign(Object.create(null), item.variables);
    const keys = fileProgramVariables(template);
    const cards = [];
    for (const key of keys) {
      const label = field(current, key, key, {required:true, multiline:true, wide:true, notify() {
        item.variables = current;
        changed();
      }});
      const input = label.querySelector('textarea');
      input.dataset.field = 'program-variable-' + key;
      input.dataset.programVariable = key;
      input.maxLength = 256;
      input.addEventListener('beforeinput', remember, {once:true});
      cards.push(label);
    }
    variables.replaceChildren(...cards);
    variables.hidden = !cards.length;
    const problem = item.filter && fileProgramFilterProblem(template);
    tidy.hidden = !item.filter || !Object.keys(current).some(key => !keys.includes(key));
    notice.classList.toggle('danger', !!problem);
    notice.textContent = problem || '素材预览显示原件。保存并应用后，可在频道直播核对滤镜和节目变量。';
    notice.hidden = !item.filter;
  }
  select.disabled = channel.clock === 'viewer' && !item.filter;
  select.oninput = null;
  select.onchange = () => {
    remember();
    if (select.value) item.filter = select.value;
    else delete item.filter;
    clearUnused(fileProgramVariables(findTemplate()));
    changed();
    updateList();
    drawVariables();
  };
  host.append(choice, notice, variables, tidy);
  drawVariables();
  return host;
}

function renderChannelProgram(source) {
  const channel = source.virtual_source;
  const state = channelSelection(channel);
  const controller = new AbortController();
  const layout = element('div', 'channel-content channel-program');
  const left = element('div', 'channel-playlist');
  const section = element('section', 'panel');
  const media = element('section', 'panel channel-media');
  if (channel.signal) {
    renderChannelPlayback(source, left);
    renderChannelSignal(media, channel, false);
    media.append(button('编辑信号', () => navigate('source', sourceIndex)));
    layout.append(left, media);
    page.append(layout);
    retainChannelEditor(controller);
    return;
  }
  const list = element('ol', 'channel-list');
  const summary = element('p', 'description');
  const playlist = channel.playlist;
  const copyMode = channel.video_mode === 'copy';
  const selected = playlist?.[state.index] || channel;
  const add = button('添加节目', () => change(items => {
    state.index = items.push({file:'', repeat:1}) - 1;
  }));
  const addLive = button('添加直播节目', () => change(items => {
    const live = {source:'', duration_ms:30000, repeat:1};
    if (items.length === 1 && !items[0].file && !Object.hasOwn(items[0], 'source')) items[0] = live;
    else state.index = items.push(live) - 1;
  }, '[data-field=source]'));
  const undo = button('撤销编排', () => {
    const previous = state.undo.pop();
    if (!previous) return;
    for (const key of ['playlist', 'file', 'start_ms', 'duration_ms', 'order', 'seed']) delete channel[key];
    Object.assign(channel, previous.content);
    state.index = previous.index;
    state.still = '';
    changed();
    render();
  }, 'quiet');
  undo.disabled = copyMode || !state.undo.length;
  add.disabled = addLive.disabled = copyMode || playlist?.length >= 32;
  const additions = row(add, addLive);
  additions.classList.add('channel-add-items');
  section.append(row(element('h2', '', playlist ? '播放列表' : '单素材'), undo), additions, summary, list);
  left.append(section);
  const properties = playlist && !state.still && !copyMode ? element('section', 'panel channel-properties') : media;
  layout.append(left, properties);
  let updatePlayback;
  if (properties !== media) {
    const itemTitle = '节目 ' + (state.index + 1) + ' 的属性';
    properties.setAttribute('aria-label', itemTitle);
    properties.append(element('h2', '', itemTitle));
    layout.classList.add('has-properties');
    left.append(media);
    // Keep the reading and tab order intact when the columns collapse.
    updatePlayback = renderChannelPlayback(source, layout);
  } else updatePlayback = renderChannelPlayback(source, left);
  page.append(layout);
  let clip;
  function editTrim(edit) {
    remember();
    for (const [field, value] of Object.entries(edit)) {
      selected[field] = value;
      trim.querySelector('[data-field="' + field + '"]').value = value;
    }
    changed();
    updateList();
    clip?.refresh();
  }
  const resize = playlist && !copyMode && !readOnlyMode ? (index, edit, scrollLeft, edge) => {
    if (index !== state.index || controller.signal.aborted) return;
    editTrim(edit);
    timeline.viewport.scrollLeft = scrollLeft;
    timeline.panel.querySelector('[data-resize-edge="' + edge + '"]')?.focus({preventScroll:true});
  } : undefined;
  const timeline = renderChannelTimeline(source, controller.signal, index => openChannelItem(sourceIndex, index), false, resize);
  page.append(timeline.panel);

  function remember() {
    const content = playlist ? {playlist:structuredClone(playlist), order:channel.order, seed:channel.seed} :
      {file:channel.file, start_ms:channel.start_ms, duration_ms:channel.duration_ms};
    if (state.undo.length === 16) state.undo.shift();
    state.undo.push({index:state.index, content});
    undo.disabled = false;
  }

  function change(modify, focus = '.channel-list [aria-current=true]') {
    remember();
    if (!playlist) {
      const first = {file:channel.file, start_ms:channel.start_ms, duration_ms:channel.duration_ms, repeat:1};
      if (first.file && !channelVideoFile(first.file) && !first.duration_ms) first.duration_ms = 5000;
      channel.playlist = first.file ? [first] : [];
      delete channel.file;
      delete channel.start_ms;
      delete channel.duration_ms;
    }
    modify(channel.playlist);
    state.still = '';
    changed();
    render();
    page.querySelector(focus)?.focus({preventScroll:true});
  }
  function move(from, to) {
    if (from === to || to < 0 || to >= playlist.length) return;
    change(items => {
      const [item] = items.splice(from, 1);
      items.splice(to, 0, item);
      state.index = to;
    });
  }
  let dragging;
  function updateList() {
    if (!channelCanPersistProgress(channel)) delete channel.persist_progress;
    updatePlayback();
    summary.textContent = copyMode ? '原码直传循环播放完整视频。要编排多个节目、设置片段和备用图，请在频道内容中切换到重新编码。' :
      playlist ? channelPlaylistSummary(channel) : '添加节目可转为顺序播放列表，原素材保留在第一项。';
    list.replaceChildren();
    for (const [i, item] of (playlist || [channel]).entries()) {
      const entry = element('li');
      const name = channelItemName(item);
      const label = element('span', 'channel-list-name');
      label.append(element('span', '', name));
      if (item.filter) label.append(element('small', '', '滤镜 · ' + item.filter));
      const select = button('', () => openChannelItem(sourceIndex, i), 'quiet channel-list-select');
      const length = item.duration_ms ? item.duration_ms / 1000 + ' 秒' : item.file && !channelVideoFile(item.file) ? '持续' : '播至片尾';
      const timing = playlist && channelItemHasWindow(item) ? ' · 有时段' : '';
      const plays = (item.repeat || 1) * (channel.order === 'weighted' ? item.weight || 1 : 1);
      const speed = item.speed_pct && item.speed_pct !== 100 ? ' · ' + item.speed_pct / 100 + '×' : '';
      select.title = item.filter ? name + ' · 滤镜 ' + item.filter : name;
      select.append(element('small', '', String(i+1)), label, element('small', '', length + speed + (plays > 1 ? ' · ' + plays + ' 次' : '') + timing));
      if (i === state.index && !state.still) select.setAttribute('aria-current', 'true');
      if (item.crop) label.append(element('small', '', '裁剪 · ' + item.crop.width + ' × ' + item.crop.height));
      if (item.rate_limit) label.append(element('small', '', item.rate_limit.window_seconds + ' 秒内最多 ' + item.rate_limit.starts + ' 次'));
      if (item.condition) label.append(element('small', '', '有变量条件'));
      entry.append(select);
      if (playlist) {
        const enabled = toggle('', !item.disabled, active => {
          setEnabled(item, active);
          entry.classList.toggle('is-disabled', !active);
          summary.textContent = channelPlaylistSummary(channel);
          timeline.refresh();
        });
        enabled.querySelector('input').setAttribute('aria-label', '启用节目 ' + (i + 1));
        entry.append(enabled);
        entry.classList.toggle('is-disabled', !!item.disabled);
        entry.draggable = true;
        entry.ondragstart = event => {
          dragging = i;
          event.dataTransfer.effectAllowed = 'move';
          event.dataTransfer.setData('text/plain', String(i));
        };
        entry.ondragover = event => {
          if (dragging === undefined || dragging === i) return;
          event.preventDefault();
          entry.dataset.drop = dragging > i ? 'before' : 'after';
        };
        entry.ondragleave = () => delete entry.dataset.drop;
        entry.ondragend = () => {
          dragging = undefined;
          list.querySelectorAll('[data-drop]').forEach(node => delete node.dataset.drop);
        };
        entry.ondrop = event => {
          if (dragging === undefined) return;
          event.preventDefault();
          move(dragging, i);
        };
        entry.append(objectMenu(entry, '节目 ' + (i + 1), () => [
          {label:'上移', disabled:i === 0, run:() => move(i, i - 1)},
          {label:'下移', disabled:i === playlist.length - 1, run:() => move(i, i + 1)},
          {label:'复制节目', disabled:playlist.length >= 32, run:() => copyItem(i)},
          {label:item.disabled ? '启用节目' : '停用节目', run:() => enabled.querySelector('input').click()},
          {label:'移除节目', disabled:playlist.length < 2, danger:true, run:() => removeItem(i)}
        ]));
      }
      list.append(entry);
    }
    timeline.refresh();
  }
  updateList();
  if (playlist) {
    const mode = channel.order || 'sequence';
    const policy = element('div', 'grid channel-order');
    const order = field({order:mode}, 'order', '播放顺序', {
      choices:{sequence:'按列表顺序', shuffle:'每轮随机打乱', weighted:'按权重随机排播'},
      wide:mode === 'sequence', notify() {}
    });
    order.addEventListener('change', event => {
      const next = event.target.value;
      if (next === mode) return;
      change(items => {
        channel.order = next;
        if (next === 'sequence') delete channel.seed;
        else channel.seed ||= 1;
        for (const item of items) {
          if (next === 'weighted') item.weight ||= 1;
          else delete item.weight;
        }
      }, '[data-field=order]');
    });
    policy.append(order);
    if (mode !== 'sequence') {
      policy.append(field(channel, 'seed', '随机种子', {min:1, max:2147483647, initial:1}));
      policy.append(element('small', 'wide', (mode === 'weighted' ? '权重决定每轮排入几次。' : '每轮每个节目排入一次。') +
        '相同节目单、种子和轮次可复现顺序。'));
    }
    summary.before(policy);
    const up = button('上移', () => move(state.index, state.index-1), 'quiet');
    const down = button('下移', () => move(state.index, state.index+1), 'quiet');
    const copy = button('复制节目', () => copyItem(state.index), 'quiet');
    const remove = button('移除节目', () => removeItem(state.index), 'quiet danger');
    up.disabled = state.still || !state.index;
    down.disabled = state.still || state.index + 1 >= playlist.length;
    copy.disabled = state.still || playlist.length >= 32;
    remove.disabled = state.still || playlist.length === 1;
    section.append(row(up, down, copy, remove));
  }
  function copyItem(index) {
    change(items => {
      state.index = index + 1;
      items.splice(state.index, 0, structuredClone(items[index]));
    });
  }
  function removeItem(index) {
    change(items => {
      items.splice(index, 1);
      state.index = Math.min(index, items.length - 1);
    });
  }
  const trim = element('div', 'grid channel-trim');
  function updateTrim() {
    trim.replaceChildren(...channelTrimFields(selected));
    if (!playlist) return;
    const video = channelVideoFile(selected.file);
    const live = Object.hasOwn(selected, 'source');
    const weighted = channel.order === 'weighted';
    trim.append(field(selected, 'repeat', '连续播放次数', {min:1, max:100, initial:1, wide:!weighted && !live && !video}));
    if (weighted) trim.append(field(selected, 'weight', '每轮权重', {min:1, max:100, initial:1}));
    if (video) {
      trim.append(field(selected, 'speed_pct', '播放速度（%）', {min:50, max:200, initial:100, hint:'50–200，按原片时间裁剪后变速。'}));
    }
    if (video || live) {
      const pairedVolume = video ? weighted : !weighted; // beside speed or live repeat count
      trim.append(field(selected, 'volume_pct', '音量（%）', {min:0, max:200, initial:100, wide:!pairedVolume,
        hint:channel.audio === 'mute' ? '频道已静音，可在频道内容启用音轨。' : '0 静音，100 为原始音量。'}));
    }
    trim.append(field(selected, 'rotate', '顺时针旋转', {choices:{0:'不旋转', 90:'90°', 180:'180°', 270:'270°'}, integer:true, initial:0}),
      field(selected, 'mirror', '旋转后镜像', {choices:{none:'不镜像', horizontal:'水平镜像', vertical:'垂直镜像', both:'水平和垂直'}, initial:'none'}));
    trim.append(numberField(selected, 'fade_in_ms', '淡入（毫秒）', 0, 5000, '从黑场过渡。填 0 直接切入。'),
      numberField(selected, 'fade_out_ms', '淡出（毫秒）', 0, 5000, '过渡到黑场。填 0 直接切出。'));
    if (!live) trim.append(renderFileProgramFilter(selected, channel, remember, updateList));
  }
  if (state.still === 'end_source') {
    renderChannelInput(media, source, channel, '片尾直播', updateList);
    media.append(button('返回节目', () => openChannelItem(sourceIndex, state.index), 'quiet'));
  } else if (state.still) {
    const isBackup = state.still === 'backup_file';
    const clear = button('清除备用图', () => {
      delete channel.backup_file;
      changed();
      render();
    }, 'quiet danger');
    clear.disabled = !channel.backup_file;
    renderChannelPicker(media, channel, controller.signal, {key:state.still, onlyImage:true,
      titleText:isBackup ? '备用图' : '片尾图', onSelect() { clear.disabled = false; }});
    if (isBackup) media.append(element('p', 'description', '暂无可播节目时自动显示备用图。有节目进入时段后恢复。导播可手动切到备用图。'));
    const tools = row(button('返回节目', () => openChannelItem(sourceIndex, state.index), 'quiet'));
    if (isBackup) tools.append(clear);
    media.append(tools);
  } else if (copyMode) {
    renderChannelPicker(media, channel, controller.signal, {onlyVideo:true, onSelect:updateList});
  } else {
    const title = playlist ? '节目 ' + (state.index + 1) : '频道素材';
    const live = Object.hasOwn(selected, 'source');
    const crop = playlist && !live ? renderChannelCrop(selected, remember, updateList) : null;
    clip = playlist && !live ? renderChannelClip(selected, (start, duration) => {
      if (start === (selected.start_ms || 0) && duration === (selected.duration_ms || 0)) return;
      editTrim({start_ms:start, duration_ms:duration});
    }, controller.signal) : null;
    if (live) renderChannelInput(media, source, selected, title + ' · 直播', updateList);
    else renderChannelPicker(media, selected, controller.signal, {titleText:title,
      previewTools:clip?.panel, onVideoPreview:clip?.attach, onAssetPreview:crop?.attach, onClipFile:clip?.select,
      timed:!!playlist || channel.end_action !== 'loop', onSelect(asset) { crop?.select(asset); updateTrim(); updateList(); }});
    if (playlist) media.append(button(live ? '改用素材' : '改用直播源', () => change(() => {
      for (const key of ['source','filter','file','start_ms','speed_pct','volume_pct','crop','rate_limit','variables']) delete selected[key];
      if (live) selected.file = '';
      else {
        selected.source = '';
        selected.duration_ms ||= 30000;
      }
    }, live ? '[aria-label="频道素材"]' : '[data-field=source]'), 'quiet'));
    updateTrim();
    trim.addEventListener('input', event => {
      updateList();
      if (['start_ms', 'duration_ms', 'speed_pct'].includes(event.target.dataset.field)) clip?.refresh();
    });
    properties.append(trim);
    if (crop) properties.append(crop.panel);
    if (playlist) properties.append(renderChannelItemWindow(selected, updateList));
    if (playlist && !live) properties.append(renderChannelItemRate(selected, remember, updateList));
    if (playlist) properties.append(renderChannelItemCondition(selected, remember, updateList));
  }
  retainChannelEditor(controller);
}

// Keep per-frame diagnostics available without pushing the transport controls
// below the fold. The compact line always includes errors and stalled frames.
function presentChannelVideo({info, signal = preview.controller.signal}) {
  const details = element('details', 'channel-diagnostics');
  const summary = element('summary', '', '查看收帧与解码耗时');
  const caption = element('p', 'description');
  info.before(caption, details);
  info.removeAttribute('aria-live');
  details.append(summary, info);
  function update() {
    const text = info.textContent;
    const open = text.indexOf('（');
    const close = text.lastIndexOf('）');
    const timing = text.includes('已显示') && open !== -1 && close > open;
    details.hidden = !timing;
    caption.textContent = timing ? text.slice(0, open) + text.slice(close + 1) : text;
  }
  update();
  const reader = new MutationObserver(update);
  reader.observe(info, {childList:true});
  signal.addEventListener('abort', () => {
    reader.disconnect();
    queueMicrotask(update);
  }, {once:true});
  return caption;
}

function renderChannelLive(source, host, signal, timeline, onProgram) {
  const privateClock = source.virtual_source.clock === 'viewer';
  const live = button('查看已应用画面', () => startPreview(source.id, null, source.id, {present:presentChannelVideo}));
  const status = element('p', 'description');
  const program = element('section', 'panel channel-live');
  if (privateClock) program.append(element('h2', '', '独立点播'), status);
  else program.append(row(element('h2', '', '频道直播'), live), previewPanel(source.id), status);
  host.append(program);
  const sync = timeline ? channelControls(source, program, signal, timeline, onProgram) : undefined;
  refreshChannelState = () => {
    live.disabled = !source._key || source.disabled || dirty || savedPendingApply || savedNeedsRestart;
    status.classList.toggle('channel-ready', !live.disabled);
    status.textContent = source.disabled ? '此频道已停用。' : savedNeedsRestart ? '重启网关后可预览新配置。' :
      live.disabled ? '先保存并应用配置，再检查频道的实时输出。' : privateClock ?
        '请在 GB 平台或 RTSP 客户端点播。每次从头播放，进度互相独立。工作台可单独预览本地素材。' : '查看已应用画面会启动正式频道，与其他观众共享播放进度。';
    sync?.(!live.disabled);
  };
  refreshChannelState();
}

function renderChannelMonitor(source) {
  const controller = new AbortController();
  const channel = source.virtual_source;
  const state = channelSelection(channel);
  const layout = element('div', 'channel-content channel-monitor');
  const media = element('section', 'panel channel-media');
  const item = channel.playlist?.[state.index] || channel;
  let syncCue;
  function selectCue(index) {
    const scrolled = timeline.viewport.scrollLeft;
    state.index = index;
    render();
    const viewport = page.querySelector('.channel-timeline-viewport');
    if (viewport) viewport.scrollLeft = scrolled;
    page.querySelector('.channel-timeline button[data-item="' + index + '"]')?.focus({preventScroll:true});
  }
  const timeline = renderChannelTimeline(source, controller.signal, selectCue, true);
  layout.append(media);
  renderChannelLive(source, layout, controller.signal, timeline, program => syncCue?.(program));
  if (channel.signal) renderChannelSignal(media, channel, false);
  else if (Object.hasOwn(item, 'source')) syncCue = renderChannelLiveCue(media, source, item, state.index, controller.signal);
  else {
    renderChannelPicker(media, item, controller.signal, {titleText:'预备素材', onlyVideo:channel.video_mode === 'copy',
      timed:!!channel.playlist?.length || channel.end_action !== 'loop',
      onAssetPreview:item.crop ? (media, signal, surface, metadata) => showChannelCrop(item, media, signal, surface, metadata) : undefined});
    media.append(element('p', 'description', (item.crop ? '预备窗口显示素材原件与裁剪框。' : '本地查看单份素材。') + '选用只写入草稿，正式频道保持当前进度。'));
  }
  if (channel.playlist?.length) {
    const select = element('select');
    select.setAttribute('aria-label', '预备节目');
    channel.playlist.forEach((item, i) => select.add(new Option((i+1) + ' · ' + channelItemName(item), i)));
    select.selectedIndex = state.index;
    select.onchange = () => { state.index = select.selectedIndex; render(); };
    media.querySelector('.channel-media-surface').after(select);
  }
  page.append(layout, timeline.panel);
  retainChannelEditor(controller);
}

function renderChannelLiveCue(host, source, item, index, signal) {
  const canvas = element('canvas');
  canvas.setAttribute('aria-label', '预备直播画面');
  canvas.hidden = true;
  const surface = element('div', 'channel-media-surface channel-live-cue');
  const label = element('p', '', channelItemName(item));
  label.append(element('small', '', item.filter ? '输入滤镜 · ' + item.filter : '直接使用来源画面'));
  surface.append(label, canvas);
  const initial = '按需以低分辨率预览直播。切换预备节目时，频道直播继续播放。';
  const status = element('p', 'description channel-cue-status', initial);
  status.setAttribute('role', 'status');
  const metrics = element('div', 'channel-cue-timing');
  const info = element('p', 'description');
  metrics.append(info);
  const caption = presentChannelVideo({info, signal});
  metrics.hidden = true;
  const open = button('打开预备画面', () => {
    if (connection) return stop(initial);
    const pending = connection = new AbortController();
    open.textContent = '关闭预备画面';
    status.textContent = '正在连接直播来源…';
    label.hidden = true;
    metrics.hidden = false;
    info.textContent = '';
    const response = streamSignal => fetch('/api/virtual-program-preview', {
      method:'POST', cache:'no-store', redirect:'error', signal:streamSignal,
      headers:{Authorization:'Bearer ' + editCode, 'Content-Type':'application/json', 'X-Config-Revision':revision},
      body:JSON.stringify({source:source.id, item_index:index+1})
    });
    startMJPEGPreview('', canvas, info, pending, null, null, '', null, false, false, false, () => {
      if (status.textContent !== '预备画面 · 频道直播保持当前进度') status.textContent = '预备画面 · 频道直播保持当前进度';
    }, response).finally(() => {
      if (connection === pending) stop(caption.textContent || '预备画面已结束，请重新打开。');
    });
  });
  const edit = button('编辑节目', () => openChannelItem(sourceIndex, index), 'quiet');
  const actions = row(open, edit);
  host.append(row(element('h2', '', '预备直播'), actions), surface, status, metrics);
  let connection;
  let conditionBlocked = Boolean(item.condition);

  function stop(reason) {
    connection?.abort();
    connection = undefined;
    canvas.hidden = metrics.hidden = true;
    canvas.width = canvas.height = 0;
    label.hidden = false;
    open.textContent = '打开预备画面';
    status.textContent = reason;
  }
  function sync() {
    const unavailable = !source._key || source.disabled || item.disabled || dirty || savedPendingApply || savedNeedsRestart || readOnlyMode;
    open.disabled = unavailable || conditionBlocked;
    if (unavailable) stop(item.disabled ? '此直播节目已停用。' : readOnlyMode ? '需要编辑权限才能预备直播。' : '请先保存并应用频道配置。');
    else if (conditionBlocked) stop('变量条件未满足，预备直播暂不可用。');
    else if (!connection) status.textContent = initial;
  }
  const refreshLive = refreshChannelState;
  refreshChannelState = () => {
    refreshLive?.();
    sync();
  };
  refreshChannelState();
  signal.addEventListener('abort', () => stop(initial), {once:true});
  suspendChannelMedia = () => stop(initial);
  return program => {
    if (!item.condition || !program) return;
    conditionBlocked = Boolean(program.condition_blocked?.includes(index + 1));
    sync();
  };
}

// Cue changes rebuild the monitor synchronously. Keep the operator only
// across that redraw, never in the document, browser storage or a URL.
function channelOperator(selection, sourceID, signal, refresh) {
  const operator = selection.operator ??= {sourceID, token:'', revision:'', busy:false, renewAfter:0};
  operator.refresh = refresh;
  function leave() {
    if (operator.refresh !== refresh) return;
    delete selection.operator;
    delete operator.refresh;
    if (!operator.busy || signal.reason === 'signout') releaseChannelOperator(operator);
  }
  signal.addEventListener('abort', () => {
    // Sign-out clears the authorization header immediately after abort.
    if (signal.reason !== 'signout') return queueMicrotask(leave);
    leave();
    operator.signedOut = true;
  }, {once:true});
  window.addEventListener('pagehide', leave, {signal});
  window.addEventListener('pageshow', event => { if (event.persisted) render(); }, {signal});
  return operator;
}

function releaseChannelOperator(operator) {
  const token = operator.token;
  operator.token = '';
  if (!token || operator.signedOut || !editCode || !revision) return;
  const unlock = {source:operator.sourceID, action:'unlock', control_revision:operator.revision};
  // Closing a tab can interrupt the reply. A lost connection expires at
  // the server without a background timer or a retry after logout.
  request('virtual-program', undefined, unlock, undefined, token).catch(() => {});
}

function channelOwnership(send) {
  const title = element('strong');
  const note = element('small');
  const label = element('div');
  label.append(title, note);
  const claim = button('独占导播', () => send('lock'), 'quiet');
  const release = button('释放导播', () => send('unlock'), 'quiet');
  const takeover = button('接管导播', () => send('takeover'), 'quiet danger');
  const panel = row(label, claim, release, takeover);
  panel.classList.add('channel-ownership');
  panel.setAttribute('role', 'group');
  panel.setAttribute('aria-label', '频道控制权');
  title.setAttribute('role', 'status');
  function update(current, disabled, guard) {
    panel.hidden = !current?.control_revision;
    if (panel.hidden) return;
    const held = current.control_lock;
    const state = !held ? 'shared' : held.owned ? 'owned' : 'other';
    if (panel.dataset.state !== state) {
      panel.dataset.state = state;
      title.textContent = held ? held.owned ? '本页独占导播' : '其他工作台独占导播' : '共享控制';
      claim.hidden = !!held;
      release.hidden = !held?.owned;
      takeover.hidden = !held || held.owned;
    }
    if (note.dataset.until !== (held?.expires_at || '')) {
      note.dataset.until = held?.expires_at || '';
      const end = held && new Date(held.expires_at).toLocaleTimeString('zh-CN', {hour12:false});
      note.textContent = !held ? '独占后，其他工作台需先接管。' : held.owned ?
        '本页可见时自动续期 · ' + end + ' 到期' : '可继续预备 · ' + end + ' 到期';
    }
    claim.disabled = takeover.disabled = disabled || guard;
    release.disabled = disabled;
  }
  return {panel, update, claim, release, takeover};
}

// A single low-rate reader belongs to the open monitor, regardless of how
// many outputs share the program. A command supersedes an older status read.
function channelControls(source, host, signal, timeline, onProgram) {
  const channel = source.virtual_source;
  const privateClock = channel.clock === 'viewer';
  const copy = channel.video_mode === 'copy';
  const selection = channelSelection(channel);
  const items = channel.playlist?.length ? channel.playlist : [channel];
  const usable = items.filter(item => !item.disabled);
  const restricted = new Set(items.filter(item => channelItemRestricted(item) || item.filter).map(item => item.file?.toLowerCase()));
  const images = [...new Set([channel.backup_file, channel.end_file, ...items.map(item => item.file)]
    .filter(file => file && !channelVideoFile(file) && !restricted.has(file.toLowerCase())))];
  const summary = element('p', 'channel-progress', '读取正式节目状态…');
  const timing = element('p', 'description channel-schedule-status');
  const airtime = element('details', 'channel-airtime');
  const airtimeLabel = element('summary');
  const airtimeStages = element('p', 'description');
  airtime.append(airtimeLabel, airtimeStages);
  airtime.hidden = true;
  const frequency = element('p', 'description channel-rate-status');
  const condition = element('p', 'description channel-condition-status');
  const feedback = element('p', 'description');
  feedback.setAttribute('role', 'status');
  const operator = channelOperator(selection, source.id, signal, refresh);
  const ownership = channelOwnership(send);
  const controls = element('div', 'channel-transport');
  // Each action has its own hit target. A poll between pointer down and up
  // must never turn a restore into resume, or a pause into resume.
  const pause = button('暂停', () => send('pause'));
  const resume = button('继续播放', () => send('resume'));
  const restore = button('恢复节目', () => send('restore'));
  const previous = button('上一条', () => send('previous'));
  const next = button('下一条', () => send('next'));
  const restart = button('从头播放', () => send('restart'));
  const jump = button('切到预备节目', () => send('jump', {item_index: channelSelection(channel).index + 1}), 'primary');
  const insert = button('插播一次', () => send('insert', {item_index: selection.index + 1}));
  insert.title = '仅播一次预备节目，随后返回此刻的位置和暂停状态。';
  const cancelInsert = button('结束插播', () => send('cancel_insert'));
  const insertStatus = element('p', 'channel-insert-status');
  insertStatus.setAttribute('role', 'status');
  insertStatus.hidden = true;
  const backup = button('切到备用图', () => send('backup', {backup_file: choose.value}));
  const emergency = button('紧急备用', () => send('backup', {backup_file: choose.value, takeover:true}), 'danger');
  const choose = element('select');
  choose.setAttribute('aria-label', '选择备用图');
  for (const image of images) choose.add(new Option(image, image));
  const seek = channelSeekControl(send);
  controls.append(summary, timing, airtime, frequency, condition, insertStatus);
  if (!privateClock) {
    const lock = button('', () => {
      selection.transportLocked = !selection.transportLocked;
      updateLock();
      draw();
    }, 'quiet');
    lock.title = '仅防止本页误触。需要限制其他工作台时，请使用独占导播。';
    function updateLock() {
      lock.textContent = selection.transportLocked ? '解除锁定' : '锁定操作';
      lock.setAttribute('aria-pressed', String(!!selection.transportLocked));
    }
    updateLock();
    const playback = copy || channel.signal ? row(restart, lock) : row(previous, pause, resume, restore, next, restart, lock);
    playback.classList.add('channel-playback');
    controls.append(ownership.panel, playback);
    if (channel.playlist?.length) {
      const target = items[selection.index];
      const nextLabel = target.disabled ? '此节目已停用' : channelItemName(target);
      const destination = element('span', '', '节目 ' + (selection.index + 1) + ' · ' + nextLabel);
      destination.id = 'channel-destination';
      jump.setAttribute('aria-describedby', destination.id);
      insert.setAttribute('aria-describedby', destination.id);
      const take = row(destination, insert, cancelInsert, jump);
      take.classList.add('channel-take');
      controls.append(take);
      const options = [jump, insert, cancelInsert, previous, next, pause, resume, restore, restart, backup, emergency,
        ownership.claim, ownership.release, ownership.takeover, lock];
      take.append(objectMenu(take, '正式节目', () => options.filter(control => control.isConnected && !control.closest('[hidden]')).map(control => ({
        label:control.textContent, disabled:control.disabled, run:() => control.click()
      }))));
    }
    if (!copy && !channel.signal) controls.append(seek.panel);
    if (images.length) controls.append(row(choose, backup, emergency));
    else if (!copy && !channel.signal) controls.append(element('small', '', '在节目编排中设置备用图、片尾图或图片节目后可切换。'));
  }
  controls.append(feedback);
  host.append(controls);
  let current, sourceState, pending, timer;
  let ready = false;
  let stale = false;

  function draw() {
    const occupied = !!current?.control_lock && !current.control_lock.owned;
    const ownershipBlocked = !ready || !current || operator.busy || stale || readOnlyMode;
    const blocked = ownershipBlocked || selection.transportLocked;
    ownership.update(current, ownershipBlocked, selection.transportLocked);
    const cannotCut = blocked || current.pending || (sourceState !== 'streaming' && sourceState !== 'ended');
    const locked = cannotCut || occupied;
    const unavailable = locked || (!current.item_index && !current.auto_backup && !current.live_source);
    const inserting = !!current?.inserting;
    timeline.update(current, ready && !stale, sourceState);
    seek.update(current, locked);
    const eligible = current?.eligible_items ?? (current?.auto_backup ? 0 : usable.length);
    const currentRate = current?.rate_limits?.find(item => item.item_index === current.item_index);
    const otherAvailable = eligible >= 2 || eligible === 1 &&
      (!current?.item_index || current.auto_backup || Boolean(currentRate?.next_available_at));
    previous.disabled = next.disabled = locked || !otherAvailable || inserting;
    restart.disabled = locked || !eligible;
    const active = current?.backup && !current.auto_backup ? restore : current?.paused ? resume : pause;
    for (const control of [pause, resume, restore]) {
      control.hidden = control !== active;
      control.disabled = unavailable || control.hidden || sourceState === 'ended' || current?.auto_backup || inserting ||
        (control === pause && !!current?.live_source);
    }
    pause.title = current?.live_source ? '直播输入无可暂停的节目进度。' : '';
    backup.hidden = occupied;
    emergency.hidden = !occupied;
    emergency.disabled = !occupied || cannotCut || !images.length;
    backup.disabled = unavailable || !images.length;
    choose.disabled = occupied ? emergency.disabled : backup.disabled;
    const selectedIndex = selection.index + 1;
    const selectedRate = current?.rate_limits?.find(item => item.item_index === selectedIndex);
    const denied = Boolean(current?.condition_blocked?.includes(selectedIndex));
    jump.disabled = locked || !eligible || denied || items[selection.index]?.disabled || Boolean(selectedRate?.next_available_at);
    insert.hidden = inserting;
    insert.disabled = jump.disabled || inserting || !!current?.backup;
    cancelInsert.hidden = !inserting;
    cancelInsert.disabled = locked || !inserting;
    insertStatus.hidden = !inserting;
    if (inserting) {
      const destination = current.return_item_index ? '节目 ' + current.return_item_index : '主线';
      const text = '临时插播 · 结束后回到' + destination + (current.return_paused ? '，保持暂停' : '继续播放');
      if (insertStatus.textContent !== text) insertStatus.textContent = text;
    }
    timing.textContent = '';
    const last = current?.last_airtime;
    airtime.hidden = !last;
    if (last && airtime.dataset.at !== last.at) {
      airtime.dataset.at = last.at;
      airtimeLabel.textContent = '上次定时开播 · 节目 ' + last.item_index + ' · 网关首帧 ' + last.total_ms + ' ms';
      airtimeStages.textContent = channelTimeString(last.at) + ' 起算，唤醒 ' + last.wake_ms + ' ms，等待资源 ' +
        last.admission_ms + ' ms，选择节目 ' + last.selection_ms + ' ms，准备素材 ' + last.stage_ms +
        ' ms，编码至网关发出首帧 ' + last.encode_ms + ' ms。接收端缓冲和显示用时另计。';
    }
    frequency.textContent = '';
    condition.textContent = denied ? '节目 ' + selectedIndex + ' · 变量条件未满足' : '';
    if (selectedRate) {
      const nextStart = channelTimeString(selectedRate.next_available_at);
      frequency.textContent = '节目 ' + selectedIndex + ' · 已播 ' + selectedRate.starts + ' / ' + selectedRate.limit + ' 次' +
        (nextStart ? ' · 额度恢复 ' + nextStart : '');
    }
    if (!ready) summary.textContent = '请应用频道配置后操作正式节目。';
    else if (current) {
      const states = {idle:'等待点播', queued:'等待处理资源', connecting:'正在加载素材', waiting_keyframe:'等待关键帧',
        retrying:'素材读取重试中', scheduled:current.condition_blocked?.length ? '暂无满足条件的节目' : '等待开播时间', ended:'本轮已结束'};
      const state = current.inserting ? '正在插播' : current.auto_backup ? '自动备用图' : states[sourceState] ||
        (current.pending ? '切换中' : current.backup ? '手动备用图' : current.paused ? '已暂停' : '播放中');
      const launches = current.video_mode === 'copy' ? '转封装 ' + (current.copy_starts || 0) + ' 次' :
        channelCodecName(current) + ' 编码器启动 ' + (current.encoder_starts || 0) + ' 次';
      const nextChange = channelTimeString(current.next_change_at);
      const storage = {pending:'等待进度存储', ready:current.progress_restored ? '已恢复进度' : '重启续播已启用', unavailable:'进度存储不可用'};
      timing.textContent = [
        (current.eligible_items != null || nextChange || current.auto_backup) && '可新播 ' + eligible + ' 项',
        nextChange && '可播状态下次变化 ' + nextChange, storage[current.progress_checkpoint]
      ].filter(Boolean).join(' · ');
      if (current.clock === 'viewer') {
        summary.textContent = state + ' · 观看中 ' + (current.viewers || 0) + ' 人 · 已预留 ' + (current.reserved_viewers || 0) + ' 路 · ' + launches;
        return;
      }
      const seconds = value => (Number(value || 0) / 1000).toFixed(1);
      const itemTime = current.item_duration_ms ? seconds(current.item_position_ms) + ' / ' + seconds(current.item_duration_ms) + ' 秒 · ' : '';
      const cycle = current.cycle_ms ? '本轮 ' + seconds(current.position_ms) + ' / ' + seconds(current.cycle_ms) + ' 秒 · ' : '';
      const ending = !inserting && current.live_source && channel.end_action === 'source' && (!current.cycle_ms || current.position_ms >= current.cycle_ms);
      if (ending) {
        summary.textContent = state + ' · 片尾直播 · ' + current.live_source + ' · ' + launches;
        return;
      }
      const live = current.live_source ? '直播 · ' + current.live_source + ' · ' : '';
      summary.textContent = state + ' · ' + live + (current.item_index && !current.auto_backup ? '节目 ' + current.item_index + ' · ' + itemTime : '') + cycle + '已跳过 ' +
        (current.skipped_items || 0) + ' 项 · ' + launches;
    }
  }
  function schedule() {
    clearTimeout(timer);
    const playing = sourceState === 'streaming' && current?.cycle_ms && !current.paused && !current.backup;
    const interval = current?.pending || current?.inserting ? 350 : playing ? 1000 : 3000;
    if (!signal.aborted && !document.hidden && ready && !operator.busy && !stale) timer = setTimeout(refresh, interval);
  }
  async function refresh() {
    if (signal.aborted || document.hidden || pending || !ready || operator.busy || stale) return;
    const read = pending = new AbortController();
    try {
      const entry = await request('virtual-program/status?source=' + encodeURIComponent(source.id), read.signal, undefined, undefined, operator.token);
      if (read.signal.aborted) return;
      sourceState = entry?.state;
      showProgram(entry?.virtual_program);
      if (!current) summary.textContent = '频道还未提供节目状态。';
      draw();
      const held = current?.control_lock;
      if (held?.owned && held.remaining_ms < 45000 && performance.now() >= operator.renewAfter) {
        operator.renewAfter = performance.now() + 15000;
        pending = undefined;
        void send('renew_lock');
      }
    } catch (error) {
      if (read.signal.aborted) return;
      if (error.status === 401) return lock('编辑码已失效，请重新登录。');
      current = undefined;
      summary.textContent = '节目状态读取失败，3 秒后重试。';
      draw();
    } finally {
      if (pending === read) pending = undefined;
      if (!read.signal.aborted) schedule();
    }
  }

  function showProgram(program) {
    current = program;
    onProgram?.(program);
    operator.revision = program?.control_revision || '';
    if (operator.token && !program?.control_lock?.owned) {
      operator.token = '';
      feedback.classList.add('danger');
      feedback.textContent = '本页的导播独占已结束。';
    }
  }

  async function send(action, details = {}) {
    const leaseOnly = ['lock','unlock','renew_lock','takeover'].includes(action);
    const takeover = action === 'takeover' || details.takeover;
    const renewing = action === 'renew_lock';
    const blocked = () => {
      if (!ready || operator.busy || stale || !current || signal.aborted || readOnlyMode || privateClock) return true;
      if (selection.transportLocked && !renewing && action !== 'unlock') return true;
      const other = current.control_lock && !current.control_lock.owned;
      if (takeover ? !other : other) return true;
      if (action === 'lock' && current.control_lock) return true;
      if ((action === 'unlock' || renewing) && !current.control_lock?.owned) return true;
      return !leaseOnly && (current.pending || (sourceState !== 'streaming' && sourceState !== 'ended'));
    };
    if (blocked()) return;
    if (takeover) {
      const controlRevision = current.control_revision;
      const emergencyCut = action === 'backup';
      const confirmed = await confirmAction(emergencyCut ? '接管并切到备用图？' : '接管此频道的导播？', emergencyCut ?
        '立即结束另一工作台的控制权并将频道全部输出切到所选备用图。正在进行的插播也会结束。' :
        '另一工作台将失去控制权。当前节目继续播出。', emergencyCut ? '接管并切备用图' : '确认接管');
      if (!confirmed) return;
      if (blocked() || current.control_revision !== controlRevision) {
        feedback.classList.add('danger');
        feedback.textContent = '导播状态已变化，请核对后重试。';
        return;
      }
    } else if (current.inserting && ['backup','restart','seek','jump'].includes(action)) {
      const item = current.item_index;
      const confirmed = await confirmAction('中止本次插播？', '这会立即停止预备节目的插播，并切换此频道的全部输出。', '中止并切换');
      if (!confirmed || blocked() || !current.inserting || current.item_index !== item) return;
    }
    pending?.abort();
    pending = undefined;
    operator.busy = true;
    draw();
    if (!renewing) feedback.textContent = leaseOnly ? '正在更新频道控制权…' : '正在控制正式节目…';
    let reloadControl = false;
    const operation = new AbortController();
    const timeout = setTimeout(() => operation.abort(), 10000);
    try {
      // Resolve commands in flight after a cue redraw or navigation. This
      // lets a late acquisition be released instead of abandoned for 120 s.
      const command = {source:source.id, action, ...details, control_revision:operator.revision || undefined};
      const result = await request('virtual-program', operation.signal, command, undefined, operator.token);
      if (result.lease_token) operator.token = result.lease_token;
      if (action === 'unlock') operator.token = '';
      delete result.lease_token;
      showProgram(result);
      if (action === 'seek') seek.reset();
      if (!renewing) {
        const messages = {lock:'已独占此频道。', unlock:'此频道已恢复共享控制。', takeover:'已接管此频道。', insert:'已请求插播一次，播完自动恢复。'};
        feedback.textContent = action === 'backup' && takeover ? '已接管并切到备用图。请核对正式画面。' :
          messages[action] || '已请求切换，请核对正式画面。';
        feedback.classList.remove('danger');
      }
    } catch (error) {
      if (error.status === 401) {
        operator.token = '';
        if (!signal.aborted) lock('编辑码已失效，请重新登录。');
        return;
      }
      feedback.classList.add('danger');
      stale = Boolean(error.staleRevision);
      if (error.code === 'program_lease_lost') operator.token = '';
      reloadControl = error.status === 409 && !stale;
      if (reloadControl) current = undefined;
      const conflicts = {program_locked:'其他工作台已独占此频道。', program_lease_lost:'本页的导播独占已结束。',
        program_control_conflict:'导播状态已变化，请核对后重试。'};
      feedback.textContent = stale ? '配置版本已变化，请重新读取并核对节目顺序。' : conflicts[error.code] || error.message;
    } finally {
      clearTimeout(timeout);
      operator.busy = false;
      if (!operator.refresh || (!ready && !signal.aborted)) releaseChannelOperator(operator);
      else if (signal.aborted || reloadControl) operator.refresh();
      if (!signal.aborted) { draw(); schedule(); }
    }
  }
  function stop() { clearTimeout(timer); pending?.abort(); pending = undefined; }
  signal.addEventListener('abort', stop, {once:true});
  document.addEventListener('visibilitychange', () => { if (document.hidden) stop(); else refresh(); }, {signal});
  return applied => {
    const start = !ready && applied;
    ready = applied;
    if (!ready) {
      stop();
      current = undefined;
      if (!operator.busy) releaseChannelOperator(operator);
    }
    draw();
    if (start) refresh();
  };
}

function channelSeekControl(send) {
  const panel = element('details', 'channel-seek');
  panel.append(element('summary', '', '跳转到本轮时间'));
  const slider = element('input');
  slider.type = 'range';
  slider.min = 0;
  slider.setAttribute('aria-label', '选择本轮位置');
  const time = element('input');
  time.type = 'number';
  time.min = 0;
  time.step = 1;
  time.required = true;
  time.setAttribute('aria-label', '跳转位置（毫秒）');
  const label = element('span', 'channel-seek-time');
  const go = button('执行跳转', () => {
    if (!go.disabled && time.reportValidity()) send('seek', {position_ms:time.valueAsNumber});
  });
  const reset = button('跟随进度', () => track(), 'quiet');
  const ms = element('label');
  ms.append(time, element('span', '', '毫秒'));
  panel.append(slider, row(ms, label, go, reset));
  let editing = false;
  let locked = true;
  let latest = 0;
  function sync() {
    const valid = time.validity.valid;
    label.textContent = valid ? channelTimecode(time.valueAsNumber) : '可填 0–' + time.max;
    slider.setAttribute('aria-valuetext', channelTimecode(slider.valueAsNumber));
    go.disabled = !editing || locked || !valid;
    reset.disabled = !editing;
  }
  function track() {
    editing = false;
    time.value = slider.value = latest;
    sync();
  }
  time.onfocus = () => { editing = true; };
  time.oninput = () => {
    editing = true;
    if (time.validity.valid) slider.value = time.value;
    sync();
  };
  slider.oninput = () => {
    editing = true;
    time.value = slider.value;
    sync();
  };
  return {panel, reset:track, update(current, unavailable) {
    panel.hidden = !(current?.cycle_ms > 0);
    if (panel.hidden) { editing = false; return; }
    const end = current.cycle_ms - 1;
    slider.max = time.max = end;
    latest = Math.min(end, current.position_ms || 0);
    locked = unavailable || current.auto_backup;
    slider.disabled = time.disabled = locked;
    if (editing) sync();
    else track();
  }};
}
