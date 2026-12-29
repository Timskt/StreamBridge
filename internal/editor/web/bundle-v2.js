'use strict';

const solutionDialog = $('solution-dialog');
let solutionSession;
const solutionMiB = 1024 * 1024;

function closeSolutionPackage() {
  solutionSession?.controller.abort();
  solutionSession = undefined;
  if (solutionDialog.open) solutionDialog.close();
}

$('solution-package').onclick = () => {
  closeMenus();
  if (!config || readOnlyMode || !variablesEnabled) return;
  $('more-toggle').focus({preventScroll: true});
  solutionDialog.showModal();
  openSolutionTab('export');
  $('solution-export-tab').focus({preventScroll: true});
};
$('solution-close').onclick = () => solutionDialog.close();
$('solution-export-tab').onclick = () => openSolutionTab('export');
$('solution-import-tab').onclick = () => openSolutionTab('import');
solutionDialog.addEventListener('cancel', event => {
  if (solutionSession?.saving) event.preventDefault();
});
solutionDialog.addEventListener('close', () => {
  if (solutionDialog.open) return;
  closeSolutionPackage();
  $('solution-body').replaceChildren();
  $('solution-actions').replaceChildren();
  if (config) $('more-toggle').focus({preventScroll: true});
});

function openSolutionTab(mode) {
  if (solutionSession?.saving) return;
  solutionSession?.controller.abort();
  const session = {controller: new AbortController(), authorization: 'Bearer ' + editCode, revision};
  solutionSession = session;
  $('solution-export-tab').setAttribute('aria-pressed', String(mode === 'export'));
  $('solution-import-tab').setAttribute('aria-pressed', String(mode === 'import'));
  solutionStatus('');
  $('solution-body').replaceChildren();
  $('solution-actions').replaceChildren();
  (mode === 'export' ? showSolutionExport : showSolutionImport)(session);
}

function solutionStatus(status, issue = '') {
  $('solution-status').textContent = status;
  $('solution-error').textContent = issue;
  $('solution-error').hidden = !issue;
}

function solutionActive(session) {
  return solutionDialog.open && solutionSession === session && !session.controller.signal.aborted;
}

async function solutionRequest(session, route, method = 'GET', mediaType, body, extraHeaders) {
  const headers = {Authorization: session.authorization, ...extraHeaders};
  if (mediaType) headers['Content-Type'] = mediaType;
  const response = await fetch('/api/' + route, {
    method, headers, body, signal: session.controller.signal, cache: 'no-store', redirect: 'error'
  });
  const data = response.headers.get('Content-Type')?.startsWith('application/zip') ? await response.blob() : await response.json().catch(() => ({}));
  if (!response.ok) {
    const error = new Error(data.error || (response.status === 409 ? '预检结果已失效，请重新预检。' : '方案包请求失败，请重试。'));
    error.status = response.status;
    error.detail = data;
    throw error;
  }
  return data;
}

function solutionFailure(session, error) {
  if (!solutionActive(session)) return;
  if (error.status === 401) {
    closeSolutionPackage();
    lock('编辑码已失效，请重新登录。');
    return;
  }
  solutionStatus('', error.message);
}

function showSolutionExport(session) {
  const chosen = new Map();
  const list = element('fieldset', 'solution-items');
  list.append(element('legend', '', '随包携带的素材'));
  const choices = element('div', 'solution-choices');
  list.append(choices);
  const selection = element('p', 'solution-muted');
  const submit = button('下载 ZIP 方案包', async () => {
    submit.disabled = true;
    list.disabled = true;
    solutionStatus('正在验证素材并打包…');
    try {
      const blob = await solutionRequest(session, 'bundle/export?version=2', 'POST', 'application/json', JSON.stringify({media: [...chosen.keys()]}));
      if (!solutionActive(session)) return;
      download(blob, 'streambridge-solution-v2.zip');
      solutionStatus('方案包已生成。');
    } catch (error) {
      solutionFailure(session, error);
    } finally {
      if (solutionActive(session)) {
        submit.disabled = false;
        list.disabled = false;
      }
    }
  }, 'primary');
  function updateSelection() {
    const bytes = [...chosen.values()].reduce((sum, n) => sum + n, 0);
    selection.textContent = chosen.size + ' / 16 个 · ' + assetSize(bytes) + ' / 64 MiB';
    for (const checkbox of choices.querySelectorAll('input')) {
      const itemSize = Number(checkbox.dataset.bytes);
      checkbox.disabled = !checkbox.checked && (chosen.size >= 16 || bytes + itemSize > 64 * solutionMiB);
    }
  }
  updateSelection();
  $('solution-body').append(
    element('p', '', '导出已保存的网关配置与暂停的工作流。勾选要随包携带的图片和视频，每个文件最多 32 MiB。'),
    element('p', 'solution-muted', '导入时需要在目标网关补齐环境变量、未随包携带的素材和服务授权。工作流内的业务文字和媒体内容也将随包分享。'),
    list, selection
  );
  $('solution-actions').append(submit);
  choices.textContent = '正在读取本机素材…';
  solutionRequest(session, 'assets?references=1').then(result => {
    if (!solutionActive(session)) return;
    const available = (result.items || []).filter(item => ['image', 'video'].includes(item.kind) &&
      (item.validated || item.issue === 'probe_required') && item.size_bytes <= 32 * solutionMiB && item.size_bytes > 0);
    const rows = available.map(item => {
      const label = element('label', 'solution-choice');
      const input = element('input');
      input.type = 'checkbox';
      input.dataset.bytes = item.size_bytes;
      input.addEventListener('change', () => {
        if (input.checked) chosen.set(item.file, item.size_bytes);
        else chosen.delete(item.file);
        updateSelection();
      });
      const references = result.references?.files?.[item.file.toLowerCase()];
      const saved = references?.items?.some(entry => entry.stage === 'saved');
      const title = element('span', 'solution-filename', item.file);
      const info = element('small', 'solution-muted', assetSize(item.size_bytes) + (saved ? ' · 已保存配置引用' : ''));
      const details = element('span', 'solution-choice-details');
      details.append(title, info);
      label.append(input, details);
      return label;
    });
    choices.replaceChildren(...rows);
    if (!rows.length) choices.append(element('p', 'solution-muted', '暂无可携带的图片或视频。仍可下载配置和工作流。'));
    else if (result.truncated) choices.append(element('p', 'solution-muted', '目录达到显示上限，仅列出已扫描的素材。'));
  }).catch(error => {
    if (!solutionActive(session)) return;
    choices.textContent = '无法列出素材，仍可下载配置和工作流。';
    solutionFailure(session, error);
  });
}

function showSolutionImport(session) {
  const input = element('input');
  input.type = 'file';
  input.accept = '.zip,application/zip';
  input.id = 'solution-file';
  const label = element('label', 'solution-file', '选择 v2 方案包（最大 69 MiB）');
  label.htmlFor = input.id;
  label.append(input);
  const detail = element('div', 'solution-plan');
  const inspect = button('预检', preview, 'primary');
  const save = button('确认替换并保存', commit, 'primary');
  save.hidden = true;
  inspect.disabled = true;
  let result;
  $('solution-body').append(
    element('p', '', '预检会列出配置变更、待加入的暂停工作流和素材冲突，检查期间不会写入目标配置。'),
    label, detail
  );
  $('solution-actions').append(inspect, save);
  input.onchange = () => {
    detail.replaceChildren();
    save.hidden = true;
    result = undefined;
    inspect.disabled = !input.files.length;
    solutionStatus('');
  };
  function upload(mode, plan) {
    const headers = {'X-Config-Revision': session.revision};
    if (plan) headers['X-Bundle-Plan'] = plan;
    return solutionRequest(session, 'bundle/import?version=2&mode=' + mode, 'POST', 'application/zip', input.files[0], headers);
  }
  async function preview() {
    if (!input.files.length) return;
    if (input.files[0].size > 69 * solutionMiB) return solutionStatus('', '方案包超过 69 MiB 上限。');
    inspect.disabled = true;
    input.disabled = true;
    save.hidden = true;
    detail.replaceChildren();
    solutionStatus('正在校验包、工作流和素材…');
    try {
      result = await upload('preview');
      if (!solutionActive(session)) return;
      detail.replaceChildren(...solutionPlan(result));
      save.hidden = result.blocked || !result.plan;
      solutionStatus(result.blocked ? '预检发现冲突。处理后请重新预检。' : '预检通过。请核对以下变更。');
      if (!save.hidden) save.focus({preventScroll: true});
    } catch (error) {
      if (error.status === 409 && solutionActive(session)) {
        try {
          const current = await request('config', session.controller.signal);
          if (solutionActive(session)) session.revision = current.revision;
        } catch { /* The server error is still shown. */ }
      }
      solutionFailure(session, error);
    } finally {
      if (solutionActive(session)) inspect.disabled = input.disabled = false;
    }
  }
  async function commit() {
    if (!result?.plan || session.saving) return;
    if (!await confirmAction('保存方案包', '保存会替换磁盘上的网关 YAML 及其凭据引用。包中新增工作流保持暂停，本机素材和已有工作流保留。', '替换并保存')) return;
    if (!solutionActive(session)) return;
    session.saving = true;
    for (const button of [inspect, save, input, $('solution-close'), $('solution-export-tab'), $('solution-import-tab')]) button.disabled = true;
    solutionStatus('正在发布素材并保存配置…');
    try {
      const saved = await upload('save', result.plan);
      if (!solutionActive(session)) return;
      closeSolutionPackage();
      clearAssetCache();
      loadConfig(saved, true);
      const labels = {restart: '请重启网关。', invalid: '请补齐服务环境变量并校验。', pending: '请点击「应用配置」。', applied: '运行中的网关已使用等效配置。'};
      message('方案包已保存。' + (labels[saved.application] || '启动网关后会读取配置。'));
    } catch (error) {
      if (error.status === 409 && solutionActive(session)) {
        save.hidden = true;
        if (error.detail?.blocked) detail.replaceChildren(...solutionPlan(error.detail));
      }
      solutionFailure(session, error);
    } finally {
      session.saving = false;
      for (const button of [inspect, save, input, $('solution-close'), $('solution-export-tab'), $('solution-import-tab')]) button.disabled = false;
    }
  }
}

function solutionPlan(result) {
  const mediaActions = {add:'新增', reuse:'复用同内容', local:'引用本机文件', missing:'缺少本机文件', conflict:'文件名冲突或文件无效'};
  const configKinds = {added:'新增', removed:'移除', changed:'修改'};
  const changes = result.changes || [];
  const lines = (section, items, format) => {
    if (!items?.length) return null;
    const list = element('ul');
    for (const item of items) list.append(element('li', '', format(item)));
    const area = element('section');
    area.append(element('h3', '', section), list);
    return area;
  };
  return [
    element('p', 'solution-muted', '保存后请校验并按提示应用。启用了文件监视时，合格的 YAML 可能自动生效。'),
    ...((result.application === 'restart' || result.application === 'invalid') ? [element('p', 'solution-attention', result.application === 'restart' ? '运行配置变更需要重启网关。' : '请检查服务环境变量和网关配置。')] : []),
    lines('配置变更 · ' + changes.length + ' 项', changes.slice(0, 60), item => configKinds[item.kind] + ' · ' + item.path),
    changes.length > 60 ? element('p', 'solution-muted', '另有 ' + (changes.length - 60) + ' 项变更。') : null,
    lines('新增工作流（暂停）', result.added_workflows, id => id),
    lines('复用本机工作流', result.reused_workflows, id => id),
    lines('工作流冲突', result.workflow_conflicts, id => id),
    lines('素材', result.media, item => mediaActions[item.status] + ' · ' + item.file)
  ].filter(Boolean);
}
