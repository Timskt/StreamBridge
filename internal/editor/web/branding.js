'use strict';

const brandingSystemTheme = matchMedia('(prefers-color-scheme: dark)');
const applySystemTheme = event => {
  if ($('login').hidden ? config?.branding?.theme === 'system' : loginTheme === 'system') {
    setTheme(event.matches);
    if (!$('login').hidden) applyAccent(loginAccent);
  }
};
if (brandingSystemTheme.addEventListener) brandingSystemTheme.addEventListener('change', applySystemTheme);
else brandingSystemTheme.addListener(applySystemTheme);

function preferredTheme() {
  try {
    const choice = localStorage.getItem('theme');
    if (choice === 'dark' || choice === 'light') return choice === 'dark';
  } catch { /* Private sessions can disable storage. */ }
  return brandingSystemTheme.matches;
}

const loginDefaults = {name: 'StreamBridge', title: '登录工作台', description: '管理视频源、输出与运行状态'};
let loginRequest;
let loginTheme;
let loginAccent;
let brandingEditor;
let brandingTheme;
const logoSlots = new Map();

function releaseLogo(node) {
  const slot = logoSlots.get(node);
  slot?.controller.abort();
  if (slot?.url) URL.revokeObjectURL(slot.url);
  logoSlots.delete(node);
}

// Changing a label or color does not require reloading the logo.
function brandMark(node, name, file, publicImage = false) {
  const title = name?.trim() || loginDefaults.name;
  let mark = node.querySelector('.mark');
  let label = node.querySelector('.brand-name');
  if (!label) {
    mark ||= element('span', 'mark');
    mark.setAttribute('aria-hidden', 'true');
    label = element('span', 'brand-name');
    node.replaceChildren(mark, label);
  }
  if (label.textContent !== title) {
    label.textContent = title;
    node.title = title;
  }
  if (file && logoSlots.get(node)?.file === file) return;
  if (!file && !logoSlots.has(node) && !mark.classList.contains('has-logo')) return;
  releaseLogo(node);
  mark.replaceChildren();
  mark.classList.remove('has-logo');
  if (!file || !publicImage && !editCode) return;
  const controller = new AbortController();
  const slot = {controller, file};
  logoSlots.set(node, slot);
  const url = publicImage ? '/login-logo' : '/api/assets/content?file=' + encodeURIComponent(file);
  const headers = publicImage ? {} : {Authorization: 'Bearer ' + editCode};
  fetch(url, {headers, cache: 'no-store', redirect: 'error', signal: controller.signal}).then(async response => {
    if (!response.ok || !['image/png', 'image/jpeg'].includes(response.headers.get('Content-Type')?.split(';')[0])) throw new Error();
    const body = await response.blob();
    if (controller.signal.aborted || body.size > 8 * 1048576) return;
    const image = element('img', 'brand-logo');
    image.alt = '';
    slot.url = URL.createObjectURL(body);
    image.src = slot.url;
    await image.decode();
    if (controller.signal.aborted) return;
    mark.classList.add('has-logo');
    mark.replaceChildren(image);
  }).catch(() => {
    if (controller.signal.aborted) return;
    releaseLogo(node);
    if (!publicImage && node.closest('#page')) message('Logo 加载失败，请检查素材文件。', 'error');
  });
}

function drawLoginBrand(parent, data, publicImage) {
  brandMark(parent.querySelector('.brand'), data.name, data.logo, publicImage);
  parent.querySelector('h1, h3').textContent = data.title?.trim() || loginDefaults.title;
  parent.querySelector('.login-description').textContent = data.description?.trim() || loginDefaults.description;
}

async function loadLoginBrand() {
  loginRequest?.abort();
  const active = new AbortController();
  loginRequest = active;
  loginTheme = loginAccent = undefined;
  drawLoginBrand($('login'), loginDefaults, true);
  document.title = loginDefaults.name + ' · 登录';
  try {
    const response = await fetch('/login-brand.json', {cache: 'no-store', redirect: 'error', signal: active.signal});
    if (!response.ok) return;
    const data = await response.json();
    if (active.signal.aborted || $('login').hidden) return;
    drawLoginBrand($('login'), data, true);
    loginTheme = data.theme;
    loginAccent = data.accent;
    setTheme(loginTheme === 'system' ? brandingSystemTheme.matches : loginTheme ? loginTheme === 'dark' : preferredTheme());
    applyAccent(loginAccent);
    document.title = (data.name?.trim() || loginDefaults.name) + ' · 登录';
  } catch { /* The embedded defaults also work offline. */ }
}

function closeBrandingEditor() {
  brandingEditor?.abort();
  brandingEditor = undefined;
  for (const node of logoSlots.keys()) if (node.closest('#page')) releaseLogo(node);
}

function resetBranding() {
  closeBrandingEditor();
  applyBranding({});
  if (!document.hidden) loadLoginBrand();
}

function applyBranding(settings) {
  loginRequest?.abort();
  releaseLogo(document.querySelector('#login .brand'));
  const name = settings.name?.trim() || loginDefaults.name;
  document.title = name + ' · 工作台';
  brandMark(document.querySelector('.toolbar .brand'), name, settings.logo_file);
  const root = document.documentElement;
  root.dataset.density = settings.density || 'normal';
  if (brandingTheme !== settings.theme) {
    brandingTheme = settings.theme;
    setTheme(settings.theme === 'system' ? brandingSystemTheme.matches : settings.theme === 'dark' || settings.theme !== 'light' && preferredTheme());
  }
  applyAccent(settings.accent);
}

function applyAccent(color) {
  const root = document.documentElement;
  const valid = /^#[0-9a-f]{6}$/i.test(color || '');
  root.classList.toggle('has-custom-brand', valid);
  if (!valid) {
    for (const key of ['--accent', '--accent-ink', '--teal', '--focus', '--tint']) root.style.removeProperty(key);
    return;
  }
  const rgb = color.slice(1).match(/../g).map(value => parseInt(value, 16));
  const luminance = values => values.map(channel => channel / 255)
    .map(v => v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4)
    .reduce((sum, channel, i) => sum + channel * [0.2126, 0.7152, 0.0722][i], 0);
  const dark = root.classList.contains('dark');
  const adjusted = rgb.slice();
  while (dark ? luminance(adjusted) < .46 : luminance(adjusted) > .135) {
    for (let i = 0; i < 3; i++) adjusted[i] = Math.round(adjusted[i] * .9 + (dark ? 25.5 : 0));
  }
  const readable = 'rgb(' + adjusted.join(',') + ')';
  root.style.setProperty('--accent', color);
  root.style.setProperty('--accent-ink', luminance(rgb) > .179 ? '#000000' : '#ffffff');
  root.style.setProperty('--teal', readable);
  root.style.setProperty('--focus', readable);
  root.style.setProperty('--tint', 'color-mix(in srgb, ' + readable + ' 9%, var(--surface))');
}

function renderBranding() {
  config.branding ||= {};
  const settings = config.branding;
  brandingEditor = new AbortController();
  const {signal} = brandingEditor;
  let syncLogoPickers;
  let beforeReset;
  const reset = button('恢复默认品牌', restoreDefaults, 'quiet');
  const openPreview = button('预览品牌设置', () => {
    const invalid = forms.querySelector('input:invalid');
    if (invalid) return invalid.reportValidity();
    update();
    message('已在本页预览。保存后，重新打开工作台或登录页即可看到更改。');
    previews.focus({preventScroll: true});
    if (matchMedia('(max-width: 1100px)').matches) {
      const toolbarHeight = document.querySelector('.toolbar').getBoundingClientRect().height;
      previews.style.scrollMarginTop = Math.ceil(toolbarHeight + 12) + 'px';
      previews.scrollIntoView({block: 'start'});
    }
  });
  const actions = row(reset, openPreview);
  actions.classList.add('brand-header-actions');
  const header = row(element('h1', '', '品牌与外观'), actions);
  header.classList.add('page-heading', 'brand-header');
  page.append(header);
  const layout = element('div', 'brand-layout');
  const forms = element('div', 'brand-forms');
  const previews = element('section', 'panel brand-sample');
  previews.setAttribute('aria-label', '品牌预览');
  previews.tabIndex = -1;
  const workbench = element('div', 'workspace-sample');
  // Reuse the authenticated toolbar image and its object URL, including late decodes.
  const identity = document.querySelector('.toolbar .brand');
  const syncSample = () => workbench.replaceChildren(identity.cloneNode(true));
  syncSample();
  const observer = new MutationObserver(syncSample);
  observer.observe(identity, {childList: true, subtree: true});
  signal.addEventListener('abort', () => observer.disconnect(), {once: true});
  const sample = element('div', 'login-sample');
  const submit = element('div', 'sample-submit primary', '登录');
  submit.append(element('span', 'arrow'));
  sample.append(element('div', 'brand'), element('h3'), element('p', 'login-description'),
    element('div', 'sample-label', '登录码'), element('div', 'sample-code', '输入登录码'), submit);
  const workbenchPreview = element('section', 'brand-preview-card');
  workbenchPreview.append(element('h3', '', '工作台'), workbench);
  const loginPreview = element('section', 'brand-preview-card');
  loginPreview.append(element('h3', '', '登录页'), sample);
  const previewGrid = element('div', 'brand-preview-grid');
  previewGrid.append(workbenchPreview, loginPreview);
  previews.append(element('h2', '', '预览'), previewGrid);
  layout.append(forms, previews);
  page.append(layout);
  const main = panel('工作台', '', undefined, forms);
  const accentField = field(settings, 'accent', '品牌色', {placeholder: '#00776f'});
  const accent = accentField.querySelector('input');
  accent.id = 'brand-accent';
  accentField.htmlFor = accent.id;
  accent.maxLength = 7;
  accent.pattern = '#[a-fA-F0-9]{6}';
  const swatch = element('input');
  swatch.type = 'color';
  swatch.setAttribute('aria-label', '选择品牌色');
  swatch.value = settings.accent || '#00776f';
  swatch.oninput = () => {
    accent.value = swatch.value;
    accent.dispatchEvent(new Event('input', {bubbles: true}));
  };
  const colorRow = row(swatch, accent);
  colorRow.classList.add('brand-color');
  const accentGroup = element('div', 'brand-color-field');
  accentGroup.append(accentField, colorRow);
  main.append(field(settings, 'name', '产品名称', {placeholder: loginDefaults.name}), accentGroup,
    field(settings, 'theme', '默认主题', {choices: {'': '沿用浏览器选择', system: '跟随系统', light: '浅色', dark: '深色'}}),
    field(settings, 'density', '信息密度', {initial: 'normal', choices: {normal: '标准', compact: '紧凑', comfortable: '宽松'}}));
  const login = panel('登录页', '下列内容在登录前公开显示。留空使用默认内容。', undefined, forms);
  login.append(field(settings, 'login_name', '显示名称', {placeholder: loginDefaults.name}),
    field(settings, 'login_title', '标题', {placeholder: loginDefaults.title}),
    field(settings, 'login_description', '说明', {wide: true, placeholder: loginDefaults.description}));
  function update() {
    if (signal.aborted) return;
    if (accent.validity.valid) swatch.value = accent.value || '#00776f';
    applyBranding(settings);
    drawLoginBrand(sample, {name: settings.login_name, title: settings.login_title, description: settings.login_description, logo: settings.login_logo_file}, false);
  }
  function validateText(node) {
    if (node.type !== 'text') return;
    const limit = node.dataset.field === 'login_description' ? 240 : 96;
    node.setCustomValidity(new TextEncoder().encode(node.value).length > limit ? '最长 ' + limit + ' 字节' : '');
  }
  function discardReset() {
    beforeReset = undefined;
    reset.textContent = '恢复默认品牌';
  }
  function restoreDefaults() {
    if (beforeReset) {
      Object.assign(settings, beforeReset.settings);
      dirty = beforeReset.dirty;
      savedPendingApply = beforeReset.savedPendingApply;
      savedNeedsRestart = beforeReset.savedNeedsRestart;
      $('reload').disabled = dirty;
      setEditState(beforeReset.label, beforeReset.kind);
      discardReset();
      message('已撤销恢复默认品牌。');
    } else {
      const keys = ['name', 'accent', 'theme', 'density', 'logo_file', 'login_name', 'login_title', 'login_description', 'login_logo_file'];
      if (!keys.some(key => settings[key])) return message('当前已使用默认品牌。');
      const state = $('edit-state');
      beforeReset = {settings: {...settings}, dirty, savedPendingApply, savedNeedsRestart, label: state.textContent, kind: state.className};
      for (const key of keys) delete settings[key];
      changed();
      reset.textContent = '撤销恢复默认';
      message('已在草稿中恢复默认品牌。继续编辑或离开此页前可以撤销。');
    }
    for (const node of forms.querySelectorAll('[data-field]')) {
      node.value = settings[node.dataset.field] ?? (node.dataset.field === 'density' ? 'normal' : '');
      validateText(node);
    }
    syncLogoPickers?.();
    update();
  }
  function editBrand() {
    if (beforeReset) discardReset();
    update();
  }
  for (const node of forms.querySelectorAll('[data-field]')) {
    validateText(node);
    node.addEventListener('input', () => {
      validateText(node);
      editBrand();
    });
  }
  update();
  if (filterEnabled) syncLogoPickers = renderBrandingLogoPickers(main, login, settings, editBrand, reset, signal);
  else previews.append(element('p', 'description', '图片素材需要 Standard 版。'));
}

const maxPublicLogoEdge = 1024;

function renderBrandingLogoPickers(main, login, settings, update, reset, signal) {
  let available = false;
  let canImport = false;
  let working = false;
  const pickers = [
    createPicker(main, 'logo_file', '工作台 Logo', '选择 Logo', '选择 Logo 文件', '上传 Logo'),
    createPicker(login, 'login_logo_file', '登录页 Logo', '选择登录页 Logo', '选择登录页 Logo 文件', '上传登录页 Logo')
  ];

  function createPicker(parent, key, title, label, fileLabel, sendLabel) {
    const picker = element('section', 'branding-logo-picker wide');
    const control = element('label');
    const select = element('select');
    select.append(new Option('默认标识', ''));
    if (settings[key]) {
      select.append(new Option(settings[key], settings[key]));
      select.value = settings[key];
    }
    select.setAttribute('aria-label', label);
    select.onchange = () => {
      settings[key] = select.value;
      upload.value = '';
      syncControls();
      changed();
      update();
    };
    control.append(element('span', '', title), select);
    const status = element('p', 'description');
    status.setAttribute('role', 'status');
    const refresh = button('刷新素材', () => run(load), 'quiet');
    const upload = element('input');
    upload.type = 'file';
    upload.accept = '.png,.jpg,.jpeg,image/png,image/jpeg';
    upload.setAttribute('aria-label', fileLabel);
    const choose = element('label', 'choose-logo');
    const filename = element('span', '', '拖放图片或从本机选择');
    choose.append(upload, filename);
    const remove = button('移除 Logo', () => {
      delete settings[key];
      select.value = '';
      upload.value = '';
      status.textContent = '已移除自定义 Logo，保存后使用内置标识。';
      syncControls();
      changed();
      update();
    }, 'quiet');
    const slot = {key, select, status, refresh, choose, upload, filename, remove, public: key === 'login_logo_file'};
    slot.send = button(sendLabel, () => run(() => importLogo(slot)));
    slot.transfer = assetUploadControl(signal, status, slot.send);
    upload.onchange = syncControls;
    choose.addEventListener('dragover', event => {
      event.preventDefault();
      choose.classList.toggle('is-dragging', canImport && !working);
    }, {signal});
    choose.addEventListener('dragleave', event => {
      if (!choose.contains(event.relatedTarget)) choose.classList.remove('is-dragging');
    }, {signal});
    choose.addEventListener('drop', event => {
      event.preventDefault();
      choose.classList.remove('is-dragging');
      if (!canImport || working || signal.aborted) return;
      const files = event.dataTransfer?.files;
      if (!files?.length) return;
      if (files.length !== 1) {
        status.textContent = '每次可上传一张图片。';
        return;
      }
      try {
        upload.files = files;
      } catch {
        status.textContent = '无法读取拖入文件，请使用本机选择图片。';
        return;
      }
      run(() => importLogo(slot));
    }, {signal});
    picker.append(row(control, refresh), row(choose, slot.send, remove), slot.transfer.controls, status);
    parent.append(picker);
    return slot;
  }

  function syncControls() {
    reset.disabled = working;
    for (const {key, select, refresh, choose, upload, filename, send, remove} of pickers) {
      refresh.disabled = working;
      select.disabled = working || !available;
      upload.disabled = working || !canImport;
      send.disabled = upload.disabled || !upload.files?.length;
      remove.disabled = working || !settings[key];
      if (upload.disabled) choose.classList.remove('is-dragging');
      filename.textContent = upload.files?.[0]?.name || '拖放图片或从本机选择';
    }
  }

  async function run(operation) {
    if (working || signal.aborted) return;
    working = true;
    syncControls();
    try {
      await operation();
    } finally {
      working = false;
      if (!signal.aborted) syncControls();
    }
  }

  async function load(saved) {
    for (const {status} of pickers) status.textContent = '正在读取素材…';
    try {
      const response = await fetch('/api/assets', {headers: {Authorization: 'Bearer ' + editCode}, cache: 'no-store', redirect: 'error', signal});
      const result = await response.json().catch(() => ({}));
      if (!response.ok) throw new Error(result.error || '读取素材失败。');
      if (signal.aborted) return;
      available = result.available !== false;
      canImport = available && result.import_enabled === true;
      const items = (result.items || []).filter(item => item.validated && /\.(png|jpe?g)$/i.test(item.file || ''));
      for (const slot of pickers) {
        const {key, select, status} = slot;
        select.replaceChildren(new Option('默认标识', ''));
        for (const item of items) {
          const oversized = slot.public && Math.max(item.width, item.height) > maxPublicLogoEdge;
          const option = new Option(item.file + ' · ' + item.width + '×' + item.height + (oversized ? ' · 超出登录页尺寸' : ''), item.file);
          option.disabled = oversized;
          select.add(option);
        }
        if (settings[key] && !items.some(item => item.file === settings[key])) select.add(new Option(settings[key] + ' · 未找到', settings[key]));
        select.value = settings[key] || '';
        if (!available) status.textContent = '素材目录未配置。请让服务设置 STREAMBRIDGE_ASSETS 指向受控目录。';
        else if (!canImport) status.textContent = '上传不可用。请确认运行 Standard 版，并检查素材目录对服务账号可写且未达到容量上限。';
        else if (slot === saved) status.textContent = '已上传并选中。保存配置后生效。';
        else status.textContent = slot.public ? 'PNG 或 JPEG，最长边 1024 像素，选中后可公开显示。' : 'PNG 或 JPEG，最大 8 MiB，仅在登录后显示。';
      }
    } catch (error) {
      if (signal.aborted) return;
      available = canImport = false;
      for (const {status} of pickers) status.textContent = (error.message || '素材目录读取失败。') + ' 请刷新素材后重试。';
    }
  }

  async function importLogo(slot) {
    const {key, upload, status} = slot;
    if (!canImport) return;
    const file = upload.files?.[0];
    if (!file || !/\.(png|jpe?g)$/i.test(file.name) || file.size > 8 * 1048576) {
      status.textContent = '请选择 8 MiB 以内的 PNG 或 JPEG 图片。';
      return;
    }
    try {
      const asset = await slot.transfer.send(file, 'image');
      if (!asset || signal.aborted) return;
      upload.value = '';
      if (slot.public && Math.max(asset.width || 0, asset.height || 0) > maxPublicLogoEdge) {
        await load();
        if (!signal.aborted) status.textContent = '图片已导入素材库。登录页 Logo 最长边为 1024 像素，请使用更小的图片。';
        return;
      }
      settings[key] = asset.file;
      changed();
      update();
      await load(slot);
    } catch (error) {
      if (!signal.aborted) status.textContent = error.message || '上传失败。';
    }
  }

  run(load);
  return () => {
    for (const {key, select, upload, status} of pickers) {
      select.value = settings[key] || '';
      upload.value = '';
      if (available) status.textContent = settings[key] ? '已恢复原来的 Logo。' : '已恢复内置标识。';
    }
    syncControls();
  };
}
