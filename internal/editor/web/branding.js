'use strict';

const brandingSystemTheme = matchMedia('(prefers-color-scheme: dark)');
const applySystemTheme = event => {
  if (config?.branding?.theme === 'system') setTheme(event.matches);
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
  if (!mark) mark = element('span', 'mark');
  mark.setAttribute('aria-hidden', 'true');
  node.replaceChildren(mark, element('span', 'brand-name', title));
  node.title = title;
  if (file && logoSlots.get(node)?.file === file) return;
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
  drawLoginBrand($('login'), loginDefaults, true);
  document.title = loginDefaults.name + ' · 登录';
  try {
    const response = await fetch('/login-brand.json', {cache: 'no-store', redirect: 'error', signal: active.signal});
    if (!response.ok) return;
    const data = await response.json();
    if (active.signal.aborted || $('login').hidden) return;
    drawLoginBrand($('login'), data, true);
    if (data.theme) setTheme(data.theme === 'system' ? brandingSystemTheme.matches : data.theme === 'dark');
    applyAccent(data.accent);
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
  const header = row(element('h1', '', '品牌与外观'), button('预览品牌设置', () => {
    if (!accent.reportValidity()) return;
    update();
    message('已预览。保存配置后，其他浏览器刷新即可看到更改。');
  }));
  page.append(header);
  const layout = element('div', 'brand-layout');
  const forms = element('div', 'brand-forms');
  const previews = element('section', 'panel brand-sample');
  previews.setAttribute('aria-label', '品牌预览');
  const sample = element('div', 'login-sample');
  sample.append(element('div', 'brand'), element('h3'), element('p', 'login-description'), element('div', 'sample-code', '登录码'), element('div', 'sample-submit', '登录'));
  previews.append(element('h2', '', '登录页预览'), sample);
  layout.append(forms, previews);
  page.append(layout);
  const main = panel('工作台', '', undefined, forms);
  const accentField = field(settings, 'accent', '品牌色', {placeholder: '#00776f'});
  const accent = accentField.querySelector('input');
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
  accentField.append(colorRow);
  main.append(field(settings, 'name', '产品名称', {placeholder: loginDefaults.name}), accentField,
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
  for (const node of forms.querySelectorAll('[data-field]')) {
    node.addEventListener('input', () => {
      if (node.type === 'text') {
        const limit = node.dataset.field === 'login_description' ? 240 : 96;
        node.setCustomValidity(new TextEncoder().encode(node.value).length > limit ? '最长 ' + limit + ' 字节' : '');
      }
      update();
    });
  }
  update();
  if (filterEnabled) renderBrandingLogoPicker(main, login, settings, update, signal);
  else previews.append(element('p', 'description', '图片素材需要 Standard 版。'));
}

function renderBrandingLogoPicker(main, login, settings, update, signal) {
  const picker = element('section', 'branding-logo-picker wide');
  const selectLogo = (key, title, label) => {
    const control = element('label', 'wide');
    const select = element('select');
    select.setAttribute('aria-label', label);
    select.onchange = () => {
      settings[key] = select.value;
      changed();
      update();
    };
    control.append(element('span', '', title), select);
    return {key, control, select};
  };
  const workspace = selectLogo('logo_file', '工作台 Logo', '选择 Logo');
  const publicLogo = selectLogo('login_logo_file', '登录页 Logo', '选择登录页 Logo');
  login.append(publicLogo.control);
  const status = element('p', 'description');
  status.setAttribute('role', 'status');
  const refresh = button('刷新素材', load, 'quiet');
  const upload = element('input');
  upload.type = 'file';
  upload.accept = '.png,.jpg,.jpeg,image/png,image/jpeg';
  upload.setAttribute('aria-label', '选择 Logo 文件');
  const importButton = button('上传 Logo', importLogo);
  const choose = element('label', 'choose-logo');
  const filename = element('span', '', '选择图片');
  choose.append(upload, filename);
  upload.onchange = () => { filename.textContent = upload.files?.[0]?.name || '选择图片'; };
  picker.append(row(workspace.control, refresh), row(choose, importButton), status);
  main.append(picker);
  function busy(value) {
    for (const control of [workspace.select, publicLogo.select, refresh, importButton, upload]) control.disabled = value;
  }
  async function load() {
    busy(true);
    status.textContent = '正在读取素材目录…';
    try {
      const response = await fetch('/api/assets', {headers: {Authorization: 'Bearer ' + editCode}, cache: 'no-store', redirect: 'error', signal});
      const result = await response.json().catch(() => ({}));
      if (!response.ok) throw new Error(result.error || '读取素材失败。');
      const items = (result.items || []).filter(item => item.validated && /\.(png|jpe?g)$/i.test(item.file || ''));
      for (const {key, select} of [workspace, publicLogo]) {
        select.replaceChildren(new Option('默认标识', ''));
        for (const item of items) {
          const option = new Option(item.file + ' · ' + item.width + '×' + item.height, item.file);
          option.disabled = key === 'login_logo_file' && Math.max(item.width, item.height) > 1024;
          select.add(option);
        }
        if (settings[key] && !items.some(item => item.file === settings[key])) select.add(new Option(settings[key] + ' · 未找到', settings[key]));
        select.value = settings[key] || '';
      }
      status.textContent = result.available === false ? '未配置素材目录。请设置 STREAMBRIDGE_ASSETS。' :
        (items.length ? '已加载 ' + items.length + ' 张图片。' : '素材目录中没有图片。') + '支持 PNG、JPEG，登录页图片最长边 1024 像素。';
      busy(false);
      importButton.disabled = upload.disabled = result.available === false || !result.import_enabled;
    } catch (error) {
      if (!signal.aborted) {
        status.textContent = error.message || '素材目录读取失败。';
        refresh.disabled = false;
      }
    }
  }
  async function importLogo() {
    const file = upload.files?.[0];
    if (!file || !/\.(png|jpe?g)$/i.test(file.name) || file.size > 8 * 1048576) {
      status.textContent = '请选择 8 MiB 以内的 PNG 或 JPEG 图片。';
      return;
    }
    busy(true);
    status.textContent = '正在上传 Logo…';
    try {
      const response = await fetch('/api/assets/import?file=' + encodeURIComponent(file.name), {
        method: 'POST', headers: {Authorization: 'Bearer ' + editCode, 'Content-Type': 'application/octet-stream'},
        body: file, cache: 'no-store', redirect: 'error', signal
      });
      const result = await response.json().catch(() => ({}));
      if (signal.aborted) return;
      if (!response.ok) throw new Error(result.error || '上传失败。');
      settings.logo_file = result.asset?.file || file.name;
      changed();
      update();
      upload.value = '';
      filename.textContent = '选择图片';
      await load();
    } catch (error) {
      if (!signal.aborted) {
        status.textContent = error.message || '上传失败。';
        busy(false);
      }
    }
  }
  load();
}
