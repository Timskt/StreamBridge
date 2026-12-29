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
    button('导出历史', () => downloadSourceHistory(source, Number(offset.value)), 'quiet'));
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
  closeRecordingFiles?.();
  const previous = document.activeElement;
  const label = previous?.getAttribute('aria-label') || previous?.textContent;
  const identity = previous?.closest('[data-source]')?.dataset.source;
  const controller = new AbortController();
  const {signal} = controller;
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
  document.body.append(dialog);
  closeRecordingFiles = dispose;
  dialog.addEventListener('close', dispose);
  dialog.showModal();
  void load('', 'refresh');

  function dispose() {
    if (signal.aborted) return;
    controller.abort();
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
