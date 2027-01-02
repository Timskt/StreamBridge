'use strict';

function channelTimecode(ms) {
  ms = Math.max(0, Math.floor(ms || 0));
  const minutes = Math.floor(ms / 60000);
  const second = String(Math.floor(ms / 1000) % 60).padStart(2, '0');
  const fraction = String(ms % 1000).padStart(3, '0');
  return String(minutes).padStart(2, '0') + ':' + second + '.' + fraction;
}

function channelClipLength(channel, item) {
  if (!(item.duration_ms > 0)) return 0;
  const fps = channel.fps || 10;
  return Math.ceil(item.duration_ms * fps / (10 * (item.speed_pct || 100))) * 1000 / fps * (item.repeat || 1);
}

// Only a known, unconditional sequence can be drawn on the program clock.
// Schedules, failed probes and seeded order can change actual occurrences.
function channelTimelineMap(channel, items, current) {
  const active = items.filter(item => !item.disabled);
  const knownOrder = !channel.order || channel.order === 'sequence';
  if (!knownOrder || !active.length || active.some(item => channelItemRestricted(item) || !channelClipLength(channel, item))) return {};
  const lengths = items.map(item => item.disabled ? 0 : channelClipLength(channel, item));
  const total = lengths.reduce((sum, length) => sum + length, 0);
  if (current && (current.skipped_items || Math.abs((current.cycle_ms || 0) - total) > 1)) return {};
  return {lengths, total};
}

function renderChannelTimeline(source, signal, onSelect, monitor = false, onResize) {
  const channel = source.virtual_source;
  const selection = channelSelection(channel);
  const items = channel.playlist?.length ? channel.playlist : [channel];
  const panel = element('section', 'panel channel-timeline');
  panel.setAttribute('aria-labelledby', 'channel-timeline-title');
  const heading = element('h2', '', '节目时间线');
  heading.id = 'channel-timeline-title';
  const mode = element('span', 'channel-timeline-mode', monitor ? '正式进度' : '草稿估算');
  const scale = element('small', 'channel-timeline-scale');
  const label = element('span', 'channel-lane-label', '频道画面');
  const viewport = element('div', 'channel-timeline-viewport');
  const axis = element('div', 'channel-timeline-axis');
  const ruler = element('div', 'channel-timeline-ruler');
  ruler.setAttribute('aria-hidden', 'true');
  const clips = element('div', 'channel-timeline-clips');
  const resizeLane = element('div', 'channel-timeline-resize-lane');
  const resizeNote = element('output', 'channel-timeline-resize-note');
  resizeNote.setAttribute('aria-live', 'off');
  const pointer = element('span', 'channel-timeline-pointer');
  pointer.setAttribute('aria-hidden', 'true');
  const zoomOut = button('缩小', () => changeZoom(zoom() / 2), 'quiet');
  const zoomIn = button('放大', () => changeZoom(zoom() * 2), 'quiet');
  const fit = button('适配全部', () => changeZoom(1), 'quiet');
  const actions = row(zoomOut, zoomIn, fit);
  const layout = element('div', 'channel-timeline-layout');
  layout.append(label, viewport);
  viewport.append(axis);
  axis.append(ruler, clips, resizeLane, pointer);
  const meta = element('p', 'description channel-timeline-note');
  meta.id = 'channel-timeline-note';
  const position = element('output', 'channel-timeline-position');
  position.setAttribute('aria-label', '正式节目位置');
  position.setAttribute('aria-live', 'off');
  const elapsed = element('progress', 'channel-item-progress');
  elapsed.setAttribute('aria-label', '当前节目进度');
  const playing = element('strong');
  const next = element('span', 'channel-timeline-next');
  const now = element('div', 'channel-timeline-now');
  now.append(playing, position, elapsed, next);
  if (!monitor) now.hidden = true;
  const rail = renderChannelEffectTracks(source, signal, monitor);
  const toolbar = element('div', 'channel-timeline-tools');
  toolbar.append(scale, actions);
  panel.append(row(heading, mode), toolbar, layout, now, meta, resizeNote);
  if (rail) panel.append(rail.panel);
  let current;
  let availability;
  let mapKey;
  let nodes = [];

  function zoom() { return selection.timelineZoom || 1; }
  function applyZoom() {
    axis.style.setProperty('--channel-timeline-zoom', zoom());
    zoomOut.disabled = fit.disabled = zoom() === 1;
    zoomIn.disabled = zoom() === 8;
    if (availability?.total) {
      const tickCount = 4 * zoom();
      ruler.replaceChildren(...Array.from({length:tickCount + 1}, (_, i) => {
        const tick = element('span', i % 2 ? 'channel-time-minor' : '', channelTimecode(availability.total * i / tickCount));
        tick.style.left = i / tickCount * 100 + '%';
        return tick;
      }));
    } else ruler.replaceChildren();
  }
  function changeZoom(factor) {
    const center = (viewport.scrollLeft + viewport.clientWidth / 2) / Math.max(1, axis.scrollWidth);
    selection.timelineZoom = factor;
    applyZoom();
    viewport.scrollLeft = center * axis.scrollWidth - viewport.clientWidth / 2;
  }

  function addResize(clip, item, index, length, offset, edge) {
    const leading = edge === 'start';
    const startMS = item.start_ms || 0;
    const outMS = startMS + item.duration_ms;
    const handle = button('', () => {}, 'channel-timeline-resize');
    handle.title = '调整节目 ' + (index + 1) + (leading ? ' 的入点' : ' 的时长');
    handle.setAttribute('aria-label', handle.title + ' · ' + (leading ? startMS : item.duration_ms) + ' 毫秒');
    handle.setAttribute('aria-describedby', meta.id);
    handle.dataset.resizeEdge = edge;
    const fps = channel.fps || 10;
    const frameMS = 1000 / fps;
    const speed = item.speed_pct || 100;
    const repeat = item.repeat || 1;
    const min = Object.hasOwn(item, 'source') ? Math.ceil(frameMS) : 1;
    const max = leading ? outMS : 600000 - startMS;
    const current = item.duration_ms;
    const total = availability.total;
    const end = offset + length;
    let drag;
    // Round only inside the requested frame's interval. At 24 fps, for
    // example, 1041 ms gives 25 frames while 1042 ms already gives 26.
    function stepFrames(delta) {
      if (!delta) return current;
      if (leading) delta = -delta;
      const target = Math.ceil(current * fps / (10 * speed)) + delta;
      const start = Math.floor((target - 1) * 10 * speed / fps) + 1;
      const end = Math.floor(target * 10 * speed / fps);
      const value = Math.round(current + delta * 10 * speed / fps);
      return Math.max(min, Math.min(max, end, Math.max(start, value)));
    }
    function describe(value) {
      const scheduled = channelClipLength(channel, {...item, duration_ms:value});
      if (leading) return '入点 ' + (outMS - value) + ' 毫秒 · 出点 ' + outMS + ' 毫秒';
      return '素材时长 ' + value + ' 毫秒 · 播出 ' + channelTimecode(scheduled);
    }
    function place(value = current) {
      const adjusted = channelClipLength(channel, {...item, duration_ms:value});
      const position = leading ? end - adjusted : offset + adjusted;
      resizeLane.style.setProperty('--resize-' + edge, position / total * 100 + '%');
      if (drag) {
        if (leading) clip.style.left = position / total * 100 + '%';
        clip.style.width = adjusted / total * 100 + '%';
      }
    }
    function reset() {
      if (!drag) return;
      const pointer = drag.pointer;
      drag = undefined;
      if (handle.hasPointerCapture(pointer)) handle.releasePointerCapture(pointer);
      clip.style.left = offset / total * 100 + '%';
      clip.style.width = length / total * 100 + '%';
      place();
      resizeNote.textContent = describe(current);
    }
    function commit(value) {
      if (value === current) return;
      const edit = {duration_ms:value};
      if (leading) edit.start_ms = outMS - value;
      onResize(index, edit, viewport.scrollLeft, edge);
    }
    handle.dataset.resizeItem = index;
    handle.onfocus = () => { resizeNote.textContent = describe(current); };
    handle.onpointerdown = event => {
      if (!event.isPrimary || event.button !== 0 || drag) return;
      event.preventDefault();
      handle.focus({preventScroll:true});
      const bounds = axis.getBoundingClientRect();
      drag = {pointer:event.pointerId, moveAt:event.clientX - bounds.left, width:bounds.width, value:current};
      handle.setPointerCapture(event.pointerId);
    };
    handle.onpointermove = event => {
      if (drag?.pointer !== event.pointerId) return;
      const dx = event.clientX - axis.getBoundingClientRect().left - drag.moveAt;
      const frames = Math.round(dx * total / (drag.width * frameMS * repeat));
      drag.value = stepFrames(frames);
      place(drag.value);
      resizeNote.textContent = describe(drag.value);
    };
    handle.onpointerup = event => {
      if (drag?.pointer !== event.pointerId) return;
      const value = drag.value;
      reset();
      commit(value);
    };
    handle.onpointercancel = handle.onlostpointercapture = reset;
    handle.onkeydown = event => {
      if (event.key === 'Escape' && drag) {
        reset();
      } else if (event.key === 'ArrowLeft' || event.key === 'ArrowRight') {
        const direction = event.key === 'ArrowRight' ? 1 : -1;
        commit(stepFrames(direction * (event.shiftKey ? 10 : 1)));
      } else return;
      event.preventDefault();
    };
    resizeLane.append(handle);
    place();
  }

  function refresh() {
    availability = channelTimelineMap(channel, items, current);
    const focused = document.activeElement?.closest('.channel-timeline-clips button[data-item]')?.dataset.item;
    mapKey = availability.total;
    const active = items.map((item, index) => ({item, index})).filter(entry => !entry.item.disabled);
    const hasMedia = active.some(({item}) => item.file || item.source || item.signal);
    clips.classList.toggle('has-scale', Boolean(availability.total));
    layout.hidden = toolbar.hidden = !hasMedia;
    pointer.hidden = true;
    nodes = [];
    clips.replaceChildren();
    resizeLane.replaceChildren();
    let offset = 0;
    for (const {item, index} of active) {
      const selectable = !monitor || Boolean(channel.playlist?.length);
      const clip = selectable ? button('', () => onSelect(index), 'channel-timeline-clip') : element('div', 'channel-timeline-clip');
      clip.dataset.item = index;
      clip.dataset.kind = item.signal ? 'signal' : Object.hasOwn(item, 'source') ? 'live' : channelVideoFile(item.file) ? 'video' : 'image';
      const name = channelItemName(item);
      clip.append(element('span', '', (channel.playlist ? (index + 1) + ' · ' : '') + name));
      const timing = [];
      if (channelClipLength(channel, item)) timing.push(channelTimecode(channelClipLength(channel, item)));
      if (item.fade_in_ms) timing.push('淡入 ' + item.fade_in_ms + ' 毫秒');
      if (item.fade_out_ms) timing.push('淡出 ' + item.fade_out_ms + ' 毫秒');
      if (channelItemHasWindow(item)) timing.push('有播放时段');
      if (item.rate_limit) timing.push('有播放频次上限');
      if (item.condition) timing.push('有变量条件');
      if (timing.length) clip.append(element('small', '', timing.join(' · ')));
      clip.title = [name, ...timing].join(' · ');
      if (selectable) {
        clip.setAttribute('aria-label', (monitor ? '预备 ' : '编辑 ') + (channel.playlist ? '节目 ' + (index + 1) + ' · ' : '') + clip.title);
        if (index === selection.index && !selection.still) clip.setAttribute('aria-current', 'true');
      }
      if (availability.total) {
        const length = availability.lengths[index];
        clip.style.left = offset / availability.total * 100 + '%';
        clip.style.width = length / availability.total * 100 + '%';
        // Bound the gradient to the same proportion the program uses when
        // short items have overlapping transition durations.
        const singleLength = length / (item.repeat || 1);
        const fades = (item.fade_in_ms || 0) + (item.fade_out_ms || 0);
        const fadesBase = Math.max(fades, singleLength);
        clip.style.setProperty('--fade-in', (item.fade_in_ms || 0) / fadesBase * 100 + '%');
        clip.style.setProperty('--fade-out', 100 - (item.fade_out_ms || 0) / fadesBase * 100 + '%');
        clip.style.setProperty('--clip-repeat', (item.repeat || 1));
        if (onResize && index === selection.index && !selection.still) {
          if (channelVideoFile(item.file)) addResize(clip, item, index, length, offset, 'start');
          addResize(clip, item, index, length, offset, 'end');
        }
        offset += length;
      }
      clips.append(clip);
      nodes.push(clip);
    }
    scale.textContent = availability.total ? '每轮  ' + channelTimecode(availability.total) : '节目顺序';
    const canResize = resizeLane.childElementCount > 0;
    resizeLane.hidden = resizeNote.hidden = !canResize;
    resizeNote.textContent = '';
    const cue = monitor && channel.playlist?.length ? ' 选中片段可预备。' : '';
    const grip = canResize ? (resizeLane.childElementCount === 2 ? ' 左柄调整入点并保留出点，右柄调整时长。' : ' 拖动尾柄调整时长。') +
      '方向键调整一帧，Shift 调十帧，Esc 取消拖动。' : '';
    meta.textContent = !hasMedia ? '选用素材或直播源后，时间线将显示已启用的节目。' : availability.total ?
      monitor ? '按实际节目进度显示。' + cue : '按配置时长估算。实际片长和解码结果以已应用节目为准。' + grip :
      '含待识别片长、时段、随机顺序或跳过项时，片段按配置序号显示。' + cue;
    applyZoom();
    if (focused !== undefined) clips.querySelector('[data-item="' + focused + '"]')?.focus({preventScroll:true});
  }

  function update(snapshot, ready, sourceState) {
    current = snapshot;
    const total = channelTimelineMap(channel, items, current).total;
    if (total !== mapKey) refresh();
    const main = current?.item_index ? items[current.item_index - 1] : null;
    const backup = current?.auto_backup || current?.backup;
    const atEnd = !current?.inserting && current?.cycle_ms > 0 && current.position_ms >= current.cycle_ms;
    const endSource = !current?.inserting && current?.live_source && channel.end_action === 'source' && (atEnd || !current.cycle_ms);
    const endImage = atEnd && channel.end_action === 'image';
    const showing = current?.inserting ? '临时插播' : sourceState === 'idle' ? '等待点播' : backup ? '备用图' :
      endSource ? '片尾直播 · ' + current.live_source : endImage ? '片尾图 · ' + channel.end_file :
      sourceState === 'ended' ? '本轮已结束' : atEnd && channel.end_action === 'hold' ? '保持末帧' : main ? channelItemName(main) : '';
    const hasPosition = ready && current?.clock !== 'viewer';
    const timelineAt = hasPosition && current?.cycle_ms > 0 && !current.auto_backup;
    mode.textContent = ready ? '正式进度' : '配置待应用';
    now.hidden = !current || !hasPosition;
    playing.textContent = showing || (sourceState === 'scheduled' ? '等待开播' : '等待节目状态');
    if (current?.inserting && main) playing.textContent += ' · ' + channelItemName(main);
    position.textContent = timelineAt ? channelTimecode(current.position_ms) + ' / ' + channelTimecode(current.cycle_ms) : '';
    elapsed.hidden = !(hasPosition && current?.item_duration_ms > 0 && !backup && !atEnd);
    if (!elapsed.hidden) {
      elapsed.max = current.item_duration_ms;
      elapsed.value = current.item_position_ms || 0;
    }
    let nextLabel = '';
    if (current?.inserting) {
      const recovery = items[(current.return_item_index || 0) - 1];
      nextLabel = '约剩 ' + channelTimecode(current.item_duration_ms - (current.item_position_ms || 0)) +
        ' · 结束后回到 ' + (recovery ? channelItemName(recovery) : '节目进度') + (current.return_paused ? '（暂停）' : '');
    } else if (timelineAt && total && main && !atEnd && !endSource && !backup) {
      const following = items.slice(current.item_index).find(item => !item.disabled) ||
        (channel.end_action === 'loop' && items.find(item => !item.disabled));
      if (following) nextLabel = '下一节目 · ' + channelItemName(following);
      else if (channel.end_action === 'source') nextLabel = '本轮结束后切到直播 · ' + channel.end_source;
      else if (channel.end_action === 'image') nextLabel = '本轮结束后显示 · ' + channel.end_file;
    }
    next.textContent = nextLabel;
    next.hidden = !nextLabel;
    pointer.hidden = !timelineAt || !total;
    if (!pointer.hidden) pointer.style.left = Math.min(100, (current.position_ms || 0) / total * 100) + '%';
    for (const clip of nodes) clip.classList.toggle('is-playing', Boolean(main && current.item_index === Number(clip.dataset.item) + 1 && !atEnd && !backup));
    rail?.setReady(ready);
  }

  refresh();
  return {panel, viewport, refresh, update};
}

// Outputs can share a filter branch. List each filter once and query only
// the expanded branch. A wall-clock or output-driven rule gets its own
// status instead of a fabricated position on the program's media clock.
function renderChannelEffectTracks(source, signal, monitor) {
  const templates = new Map(config.filters.map((filter, index) => [filter.id, {filter, index}]));
  const branches = appearanceBranches(source, templates);
  if (!branches.size) return;
  const panel = element('div', 'channel-effect-tracks');
  panel.append(element('h3', '', '输出图层与场景'));
  let ready = false;
  let selected;
  let timer;
  let waiting;
  const tracks = [];

  function group(title, content, body) {
    if (!content.length) return;
    const track = element('div', 'channel-effect-track');
    track.append(element('span', 'channel-lane-label', title));
    const entries = element('div', 'channel-effect-entries');
    entries.append(...content);
    track.append(entries);
    body.append(track);
  }

  function stop() {
    clearTimeout(timer);
    waiting?.abort();
    waiting = undefined;
  }
  async function poll() {
    if (!monitor || !ready || signal.aborted || document.hidden || !selected?.details.open || !selected.hasRules || waiting) return;
    const branch = selected;
    const read = waiting = new AbortController();
    try {
      const params = new URLSearchParams({source:branch.sourceID, filter:branch.filterID});
      const {current} = await request('appearance?' + params, read.signal);
      if (!read.signal.aborted) branch.update(current);
    } catch (error) {
      if (read.signal.aborted) return;
      if (error.status === 401) return lock('编辑码已失效，请重新登录。');
      branch.update(undefined, '暂时无法读取规则状态');
    } finally {
      if (waiting === read) waiting = undefined;
      if (!read.signal.aborted) timer = setTimeout(poll, 4000);
    }
  }

  for (const {index, filter, sourceID, filterID, labels} of branches.values()) {
    const details = element('details');
    const summary = element('summary');
    summary.append(element('strong', '', filter.id), element('span', '', labels.join('，')));
    const body = element('div', 'channel-effect-body');
    const rules = [];
    const categories = new Map();
    function entry(category, title, caption, rule, edit) {
      if (!categories.has(category)) categories.set(category, []);
      const visit = button(title, edit, 'quiet');
      visit.disabled = readOnlyMode;
      const badge = element('small', '', caption || '');
      badge.hidden = !caption;
      const node = element('div', 'channel-effect-item');
      node.append(visit, badge);
      if (rule?.id) rules.push({id:rule.id, badge, caption});
      categories.get(category).push(node);
    }
    function addLayer(layer, layerIndex, kind, scene, sceneName, enclosingRule) {
      if (layer.disabled) return;
      const rule = layer.appearance || enclosingRule;
      const category = layer.type === 'video' ? '视频插播' : layer.type === 'image' ? '图片叠加' :
        ['text','clock','widget'].includes(layer.type) ? '字幕与数据' : '滤镜效果';
      const name = layer.name || layer.file || layerTypes[layer.type] || layer.type;
      const scope = rule?.mode ? appearanceModes[rule.mode] : kind === 'base' ? '常驻' : '跟随场景';
      entry(category, name, [sceneName, scope, rule?.id].filter(Boolean).join(' · '), rule,
        () => openLayerReference(index, kind, scene, layerIndex));
    }
    const rule = filter.appearance;
    if (rule) entry('模板规则', filter.id, appearanceModes[rule.mode], rule, () => {
      openAppearanceReference(index, 'base', null, null, rule.id);
      page.querySelector('[data-appearance-scope="template"] > summary')?.focus();
    });
    filter.layers?.forEach((layer, i) => addLayer(layer, i, 'base', null, '', rule));
    filter.scenes?.forEach((scene, i) => {
      if (scene.disabled) return;
      const name = scene.name || scene.id || '定时场景 ' + (i + 1);
      entry('场景切换', name, appearanceModes[scene.appearance?.mode] || '定时场景', scene.appearance,
        () => openLayerReference(index, 'schedule', i, 0));
      scene.layers?.forEach((layer, j) => addLayer(layer, j, 'schedule', i, name, scene.appearance));
    });
    filter.director_scenes?.forEach(scene => {
      if (scene.disabled) return;
      const name = scene.name || scene.id;
      entry('场景切换', name, appearanceModes[scene.appearance?.mode] || '导播场景', scene.appearance,
        () => openLayerReference(index, 'director', scene, null));
      scene.layers?.forEach((layer, j) => addLayer(layer, j, 'director', scene, name, scene.appearance));
    });
    for (const category of ['模板规则','视频插播','图片叠加','字幕与数据','滤镜效果','场景切换']) {
      group(category, categories.get(category) || [], body);
    }
    if (!body.children.length) body.append(element('p', 'description', '此模板未包含图层、场景或出现规则。'));
    const branch = {details, sourceID, filterID, hasRules:rules.length !== 0, update(current, failure = '') {
      const statuses = new Map((current?.appearances || []).map(status => [status.id, status]));
      for (const {id, badge, caption} of rules) {
        const status = statuses.get(id);
        const parts = status ? [appearanceStates[status.state] || status.state, appearanceReasons[status.reason],
          status.next_at && '下次 ' + appearanceTime(status.next_at),
          status.expires_at && '结束 ' + appearanceTime(status.expires_at),
          status.live_duration?.remaining_seconds != null && '还需 ' + appearanceDuration(status.live_duration.remaining_seconds)] : [failure];
        badge.textContent = [caption, ...parts].filter(Boolean).join(' · ');
      }
    }};
    details.addEventListener('toggle', () => {
      if (details.open) {
        if (selected === branch) return;
        if (selected) selected.details.open = false;
        stop();
        selected = branch;
        poll();
      } else if (selected === branch) {
        stop();
        selected = undefined;
      }
    });
    tracks.push(branch);
    details.append(summary, body);
    panel.append(details);
  }
  signal.addEventListener('abort', stop, {once:true});
  if (monitor) document.addEventListener('visibilitychange', () => { if (document.hidden) stop(); else poll(); }, {signal});
  return {panel, setReady(value) {
    if (ready === value) return;
    ready = value;
    if (ready) poll();
    else {
      stop();
      tracks.forEach(track => track.update());
    }
  }};
}
