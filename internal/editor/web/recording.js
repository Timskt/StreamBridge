'use strict';

let closeRecordingFiles;
const maxBrowserRecordingBytes = 64 * 1024 * 1024;

function appendHistoryActions(controls, source) {
  controls.classList.add('history-controls');
  const offset = element('select');
  offset.setAttribute('aria-label', source + ' 历史偏移');
  for (const [seconds, label] of [[0, '最近'], [5, '5 秒前'], [10, '10 秒前'], [30, '30 秒前'], [60, '1 分钟前']]) {
    offset.add(new Option(label, seconds));
  }
  controls.append(offset,
    button('历史索引', () => showSourceHistory(source, Number(offset.value)), 'quiet'),
    button('历史预览', () => {
      const offsetSeconds = Number(offset.value);
      startPreview(source, null, source + '/history/' + offsetSeconds, {history: {seconds: 10, offsetSeconds}});
    }, 'quiet'),
    button('历史截图', () => openHistorySnapshot(source, offset.value), 'quiet'),
    button('导出历史', () => downloadSourceHistory(source, Number(offset.value)), 'quiet'));
}

function showArchiveDialog(dialog, onClose) {
  closeRecordingFiles?.();
  const previous = document.activeElement;
  const label = previous?.getAttribute('aria-label') || previous?.textContent;
  const identity = previous?.closest('[data-source]')?.dataset.source;
  const controller = new AbortController();
  const {signal} = controller;
  function dispose() {
    if (signal.aborted) return;
    controller.abort();
    onClose?.();
    dialog.close();
    dialog.remove();
    closeRecordingFiles = undefined;
    let focus = previous;
    if (!focus?.isConnected && identity) {
      const candidates = document.querySelectorAll('#live [data-source=' + CSS.escape(identity) + '] button');
      focus = [...candidates].find(node => (node.getAttribute('aria-label') || node.textContent) === label);
    }
    focus?.focus({preventScroll: true});
  }
  document.body.append(dialog);
  closeRecordingFiles = dispose;
  dialog.addEventListener('close', dispose);
  dialog.showModal();
  return {signal, dispose};
}

function openHistorySnapshot(source, initialOffset) {
  const dialog = element('dialog', 'recording-dialog action-dialog history-snapshot-dialog');
  const heading = element('h2', '', '历史截图');
  heading.id = 'history-snapshot-heading';
  dialog.setAttribute('aria-labelledby', heading.id);
  const close = button('关闭', () => dispose());
  close.autofocus = true;
  const header = element('header', 'recording-title');
  header.append(heading, close);
  const form = element('form', 'history-snapshot-form');
  const mode = element('select');
  mode.id = 'history-snapshot-time-mode';
  mode.add(new Option('距现在', 'relative'));
  mode.add(new Option('本地日期和时间', 'absolute'));
  const timeMode = element('label', '', '截图时间');
  timeMode.htmlFor = mode.id;
  timeMode.append(mode);
  const offset = element('input');
  Object.assign(offset, {type: 'number', min: 0, max: 3600, step: 1, value: initialOffset, required: true});
  const relative = element('label', '', '距今秒数');
  relative.append(offset);
  const date = element('input');
  Object.assign(date, {type: 'datetime-local', step: '.001', disabled: true, required: true});
  const absolute = element('label', '', '本地日期和时间');
  absolute.append(date);
  absolute.hidden = true;
  const times = element('div', 'history-snapshot-fields');
  times.append(timeMode, relative, absolute);
  const useRegion = element('input');
  useRegion.type = 'checkbox';
  const regionLabel = element('label', 'switch history-snapshot-region-toggle');
  regionLabel.append(useRegion, element('span', '', '裁剪区域'));
  const region = element('fieldset', 'history-snapshot-fields');
  region.hidden = region.disabled = true;
  const fields = [['左边距（%）', 0], ['上边距（%）', 0], ['宽度（%）', 50], ['高度（%）', 50]].map(([text, value], i) => {
    const label = element('label', '', text);
    const input = element('input');
    Object.assign(input, {type: 'number', min: i < 2 ? 0 : '.1', max: 100, step: '.1', value, required: true});
    label.append(input);
    region.append(label);
    return input;
  });
  const status = element('p', 'description');
  status.setAttribute('role', 'status');
  const output = element('img', 'history-snapshot-image');
  output.alt = source + ' 历史截图';
  output.hidden = true;
  const preview = element('button', 'primary', '预览截图');
  preview.type = 'submit';
  const download = button('下载 JPEG', () => {
    if (!blobUrl) return;
    const link = element('a');
    link.href = blobUrl;
    link.download = 'streambridge-history-' + captured + (useRegion.checked ? '-region' : '') + '.jpg';
    dialog.append(link);
    link.click();
    link.remove();
  });
  download.disabled = true;
  const tools = element('footer', 'recording-pagination');
  tools.append(preview, download);
  form.append(times, regionLabel, region, status, output, tools);
  dialog.append(header, element('p', 'description', source + ' · 取指定时刻或之前最近的原画'), form);
  let active, blobUrl, captured, pinned;
  const {dispose} = showArchiveDialog(dialog, clearResult);

  function clearResult() {
    active?.abort();
    active = undefined;
    preview.disabled = false;
    download.disabled = true;
    if (blobUrl) URL.revokeObjectURL(blobUrl);
    blobUrl = undefined;
    output.removeAttribute('src');
    output.hidden = true;
    status.textContent = '';
  }

  function newTime() {
    pinned = undefined;
    clearResult();
  }

  mode.onchange = () => {
    const byDate = mode.value === 'absolute';
    absolute.hidden = date.disabled = !byDate;
    relative.hidden = offset.disabled = byDate;
    newTime();
  };
  offset.oninput = date.oninput = newTime;
  useRegion.onchange = () => {
    region.hidden = region.disabled = !useRegion.checked;
    clearResult();
  };
  for (const input of fields) input.oninput = clearResult;

  form.onsubmit = async event => {
    event.preventDefault();
    clearResult();
    const query = new URLSearchParams({source});
    if (pinned || mode.value === 'absolute') {
      const time = pinned || new Date(date.value).getTime();
      if (!Number.isFinite(time)) {
        status.textContent = '请选择有效的日期和时间。';
        return;
      }
      query.set('at_unix_ms', time);
    } else query.set('offset_seconds', offset.value);
    if (useRegion.checked) {
      const crop = fields.map(input => Math.round(input.valueAsNumber * 10));
      if (crop[0] + crop[2] > 1000 || crop[1] + crop[3] > 1000) {
        status.textContent = '区域超出画面，请调整边距或尺寸。';
        return;
      }
      query.set('region', crop.join(','));
    }
    const request = active = new AbortController();
    preview.disabled = true;
    status.textContent = '正在解码历史画面…';
    try {
      const response = await fetch('/api/source-history/snapshot?' + query, {
        headers: {Authorization: 'Bearer ' + editCode}, cache: 'no-store', redirect: 'error', signal: request.signal
      });
      if (request.signal.aborted) return;
      if (response.status === 401) return lock('登录码已失效，请重新登录。');
      if (response.status === 204) {
        status.textContent = '该时刻没有可解码的历史帧。';
        return;
      }
      if (!response.ok) {
        const info = await response.json().catch(() => ({}));
        throw new Error(info.error || '历史截图暂时不可用。');
      }
      const bytes = Number(response.headers.get('Content-Length'));
      if (!Number.isInteger(bytes) || bytes < 1 || bytes > 8 * 1024 * 1024) throw new Error('截图大小超出限制。');
      const image = await response.blob();
      if (request.signal.aborted) return;
      captured = Number(response.headers.get('X-StreamBridge-Capture-Unix-Ms'));
      if (image.type !== 'image/jpeg' || image.size !== bytes || !Number.isSafeInteger(captured) || captured <= 0) {
        throw new Error('无法读取截图或帧时间。');
      }
      pinned = captured;
      blobUrl = URL.createObjectURL(image);
      output.src = blobUrl;
      output.hidden = false;
      download.disabled = false;
      const time = new Date(captured);
      status.textContent = '已定位到 ' + time.toLocaleString('zh-CN', {hour12: false}) + '.' + String(time.getMilliseconds()).padStart(3, '0') +
        '。调整区域会沿用此时间。';
    } catch (error) {
      if (!request.signal.aborted) status.textContent = error.message || '无法读取历史截图。';
    } finally {
      if (active === request) {
        active = undefined;
        preview.disabled = false;
      }
    }
  };
}

async function recordingRequest(path, query, signal) {
  const response = await fetch('/api/recording/' + path + '?' + new URLSearchParams(query), {
    headers: {Authorization: 'Bearer ' + editCode}, redirect: 'error', cache: 'no-store', signal
  });
  if (response.status === 401) {
    lock('登录码已失效，请重新登录。');
    throw new DOMException('会话结束', 'AbortError');
  }
  if (!response.ok) {
    const result = await response.json().catch(() => ({}));
    throw new Error(result.error || '录像暂时不可用。');
  }
  return response;
}

function recordingSize(bytes) {
  return bytes >= 1048576 ? (bytes / 1048576).toFixed(1) + ' MiB' : Math.ceil(bytes / 1024) + ' KiB';
}

function openRecordingFiles(source) {
  const dialog = element('dialog', 'recording-dialog action-dialog');
  const heading = element('h2', '', '已完成录像');
  heading.id = 'recording-files-heading';
  dialog.setAttribute('aria-labelledby', heading.id);
  const close = button('关闭', () => dispose());
  close.autofocus = true;
  const title = element('header', 'recording-title');
  title.append(heading, close);
  const intro = element('p', '', source);
  const list = element('ul', 'recording-files');
  const status = element('p', 'description');
  status.setAttribute('role', 'status');
  const toolbar = element('footer', 'recording-pagination');
  const back = button('上一页', () => void load(cursors.at(-2), 'back'));
  const more = button('下一页', () => void load(nextBefore, 'more'));
  const refresh = button('刷新', () => void load('', 'refresh'));
  toolbar.append(back, more, refresh);
  const canSaveStream = typeof window.showSaveFilePicker === 'function';
  const cursors = [''];
  let nextBefore, loading = false, downloading = false;
  dialog.append(title, intro, status, list, toolbar);
  const {signal, dispose} = showArchiveDialog(dialog);
  void load('', 'refresh');

  function syncActions() {
    back.disabled = loading || downloading || cursors.length < 2;
    more.disabled = loading || downloading || !nextBefore;
    refresh.disabled = loading || downloading;
    for (const action of list.querySelectorAll('button')) action.disabled = loading || downloading || action.dataset.tooLarge === 'yes';
  }

  async function load(before, direction) {
    if (loading || downloading || before === undefined) return;
    loading = true;
    syncActions();
    status.textContent = '正在读取录像…';
    try {
      const response = await recordingRequest('files', {source, before, limit: '20'}, signal);
      const result = await response.json();
      if (signal.aborted) return;
      if (direction === 'more') cursors.push(before);
      if (direction === 'back') cursors.pop();
      if (direction === 'refresh') cursors.length = 1;
      nextBefore = result.next_before;
      const files = result.files || [];
      list.replaceChildren(...files.map(fileRow));
      status.textContent = files.length ? '第 ' + cursors.length + ' 页 · ' + files.length + ' 项' : '当前没有已完成的录像。';
    } catch (error) {
      if (!signal.aborted) status.textContent = error.message || '无法读取录像。';
    } finally {
      loading = false;
      syncActions();
    }
  }

  function fileRow(item) {
    const card = element('li', 'recording-file');
    const label = element('div');
    const when = new Date(item.started_at).toLocaleString('zh-CN', {hour12: false});
    const kind = item.kind === 'event' ? '事件录像' : '循环录像';
    label.append(element('strong', '', kind + ' · ' + when), element('small', '', recordingSize(item.size) + ' · ' + item.name));
    const save = button('下载', () => void fetchFile(item));
    save.setAttribute('aria-label', '下载 ' + item.name);
    if (item.size > maxBrowserRecordingBytes && !canSaveStream) {
      save.dataset.tooLarge = 'yes';
      label.append(element('small', 'recording-note', '此浏览器可直接下载最多 64 MiB。大文件可使用可信 HTTPS 及支持流式保存的浏览器，或通过认证 API 下载。'));
    }
    card.append(label, save);
    return card;
  }

  async function fetchFile(item) {
    if (downloading) return;
    let writer, response;
    downloading = true;
    syncActions();
    status.textContent = '正在下载 ' + item.name;
    try {
      let handle;
      if (item.size > maxBrowserRecordingBytes && canSaveStream) {
        handle = await window.showSaveFilePicker({suggestedName: item.name});
      }
      if (signal.aborted) return;
      response = await recordingRequest('content', {source, file: item.name}, signal);
      const length = Number(response.headers.get('Content-Length'));
      if (!Number.isSafeInteger(length) || length < 1 || length !== item.size) {
        throw new Error('录像已变化，请刷新列表。');
      }
      if (handle) {
        writer = await handle.createWritable();
        await response.body.pipeTo(writer, {signal});
      } else if (length <= maxBrowserRecordingBytes) {
        const blob = await response.blob();
        if (blob.size !== length) throw new Error('下载中断，请重试。');
        if (!signal.aborted) download(blob, item.name);
      } else {
        throw new Error('此浏览器需要流式保存才能下载该文件。');
      }
      if (!signal.aborted) status.textContent = '已下载 ' + item.name;
    } catch (error) {
      await writer?.abort().catch(() => {});
      if (error.name !== 'AbortError') await response?.body?.cancel().catch(() => {});
      if (!signal.aborted) status.textContent = error.name === 'AbortError' ? '已取消下载。' : error.message || '下载录像失败。';
    } finally {
      downloading = false;
      syncActions();
    }
  }
}
