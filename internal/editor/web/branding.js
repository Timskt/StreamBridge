"use strict";

let brandingRevision = '';
let brandingLogo;
let brandingRequest;
let brandingAssetsRequest;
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

function resetBranding() {
  brandingRequest?.abort();
  brandingAssetsRequest?.abort();
  brandingRequest = undefined;
  if (brandingLogo) URL.revokeObjectURL(brandingLogo);
  brandingLogo = undefined;
  brandingRevision = '';
  applyBranding({});
}

async function loadBrandingAssets(signal) {
  const response = await fetch('/api/assets', {
    headers: {Authorization: 'Bearer ' + editCode}, cache: 'no-store', redirect: 'error', signal
  });
  const result = await response.json().catch(() => ({}));
  if (!response.ok) throw new Error(result.error || '素材目录读取失败。');
  return result;
}

function renderBrandingLogoPicker(container, settings) {
  const picker = element('section', 'branding-logo-picker');
  picker.append(element('h3', '', 'Logo'), element('p', 'description', '从已校验的 PNG 或 JPEG 素材中选择。上传后仍需保存配置才会生效。'));
  const controls = row();
  const select = element('select');
  select.setAttribute('aria-label', '选择 Logo');
  select.add(new Option('不使用 Logo', ''));
  const status = element('p', 'description');
  status.textContent = '正在读取素材目录…';
  const refresh = button('刷新素材', load);
  const upload = element('input');
  upload.type = 'file';
  upload.accept = '.png,.jpg,.jpeg,image/png,image/jpeg';
  upload.setAttribute('aria-label', '选择 Logo 文件');
  const importButton = button('上传 Logo', importLogo);
  controls.append(select, refresh, upload, importButton);
  picker.append(controls, status);
  container.append(picker);
  let assets = [];

  function selectCurrent() {
    select.value = settings.logo_file || '';
  }

  function load() {
    brandingAssetsRequest?.abort();
    const controller = new AbortController();
    brandingAssetsRequest = controller;
    select.disabled = true;
    refresh.disabled = true;
    importButton.disabled = true;
    status.textContent = '正在读取素材目录…';
    loadBrandingAssets(controller.signal).then(result => {
      assets = (result.items || []).filter(item => item.validated && /\\.(png|jpe?g)$/i.test(item.file || ''));
      select.replaceChildren(new Option('不使用 Logo', ''));
      for (const item of assets) select.add(new Option(item.file + ' · ' + item.width + '×' + item.height, item.file));
      selectCurrent();
      status.textContent = result.available === false ? '未配置素材目录。可设置 STREAMBRIDGE_ASSETS 后刷新。' : assets.length ? '已加载 ' + assets.length + ' 个图片素材。' : '素材目录中没有可用 PNG/JPEG。';
    }).catch(error => {
      if (error.name !== 'AbortError') status.textContent = error.message || '素材目录读取失败。';
    }).finally(() => {
      if (!controller.signal.aborted) {
        select.disabled = false;
        refresh.disabled = false;
        importButton.disabled = false;
      }
    });
  }

  select.onchange = () => {
    settings.logo_file = select.value;
    changed();
    applyBranding(settings);
  };

  async function importLogo() {
    const file = upload.files?.[0];
    if (!file) return;
    if (!/^image\/(png|jpeg)$/.test(file.type) && !/\.(png|jpe?g)$/i.test(file.name)) {
      status.textContent = 'Logo 只支持 PNG 或 JPEG。';
      return;
    }
    importButton.disabled = true;
    status.textContent = '正在上传 Logo…';
    try {
      const response = await fetch('/api/assets/import?file=' + encodeURIComponent(file.name), {
        method: 'POST', headers: {Authorization: 'Bearer ' + editCode, 'Content-Type': 'application/octet-stream'},
        body: file, cache: 'no-store', redirect: 'error'
      });
      const result = await response.json().catch(() => ({}));
      if (!response.ok) throw new Error(result.error || 'Logo 上传失败。');
      settings.logo_file = result.asset?.file || file.name;
      changed();
      applyBranding(settings);
      status.textContent = 'Logo 已上传并显示预览。请保存配置。';
      load();
    } catch (error) {
      status.textContent = error.message || 'Logo 上传失败。';
    } finally {
      importButton.disabled = false;
    }
  }

  load();
}

function applyBranding(settings) {
  const key = JSON.stringify(settings || {});
  if (key === brandingRevision) return;
  const previous = brandingRevision ? JSON.parse(brandingRevision) : {};
  brandingRevision = key;
  brandingRequest?.abort();
  if (brandingLogo) URL.revokeObjectURL(brandingLogo);
  brandingLogo = undefined;
  const name = settings.name?.trim() || 'StreamBridge';
  document.title = name + ' · 工作台';
  document.querySelectorAll('.brand').forEach(node => {
    const mark = element('span', 'mark');
    mark.setAttribute('aria-hidden', 'true');
    node.replaceChildren(mark, document.createTextNode(name));
    node.title = name;
  });
  const root = document.documentElement;
  const validColor = /^#[0-9a-f]{6}$/i.test(settings.accent || '');
  root.classList.toggle('has-custom-brand', validColor);
  if (validColor) {
    root.style.setProperty('--teal', settings.accent);
    root.style.setProperty('--focus', settings.accent);
    const rgb = settings.accent.slice(1).match(/../g).map(value => parseInt(value, 16) / 255);
    const luminance = rgb.map(value => value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4)
      .reduce((sum, value, index) => sum + value * [0.2126, 0.7152, 0.0722][index], 0);
    root.style.setProperty('--accent-ink', luminance > 0.179 ? '#071e28' : '#ffffff');
  } else {
    for (const property of ['--teal', '--focus', '--accent-ink']) root.style.removeProperty(property);
  }
  if (settings.theme !== previous.theme) {
    setTheme(settings.theme === 'dark' || settings.theme !== 'light' && preferredTheme());
  }
  if (!settings.logo_file || !editCode) return;
  const controller = new AbortController();
  brandingRequest = controller;
  fetch('/api/assets/content?file=' + encodeURIComponent(settings.logo_file), {
    headers: {Authorization: `Bearer ${editCode}`}, cache: 'no-store', redirect: 'error', signal: controller.signal
  }).then(async response => {
    if (!response.ok || !['image/png', 'image/jpeg'].includes(response.headers.get('Content-Type')?.split(';')[0])) return;
    const body = await response.blob();
    if (controller.signal.aborted || body.size > 8 * 1048576) return;
    brandingLogo = URL.createObjectURL(body);
    document.querySelectorAll('.brand .mark').forEach(mark => {
      const image = element('img', 'brand-logo');
      image.alt = '';
      image.src = brandingLogo;
      image.addEventListener('error', () => image.remove(), {once: true});
      mark.classList.add('has-logo');
      mark.append(image);
    });
  }).catch(() => { /* Keep the native brand mark when the optional asset is unavailable. */ });
}

function renderBranding() {
  config.branding ||= {};
  const settings = config.branding;
  const fields = panel('工作台品牌', '保存配置后，名称、主题与品牌色用于此实例。Logo 使用受控素材目录内的 PNG 或 JPEG。');
  fields.append(
    field(settings, 'name', '产品名称', {placeholder: 'StreamBridge'}),
    field(settings, 'accent', '品牌色', {placeholder: '#00776f'}),
    field(settings, 'theme', '默认主题', {choices: {'': '沿用浏览器选择', system: '跟随系统', light: '浅色', dark: '深色'}})
  );
  renderBrandingLogoPicker(fields, settings);
  fields.append(button('预览品牌设置', () => {
    if (settings.accent && !/^#[0-9a-f]{6}$/i.test(settings.accent)) {
      message('品牌色需要使用 #RRGGBB。', 'error');
      return;
    }
    applyBranding(settings);
    message('品牌预览已显示。保存配置后保留到下一次登录。');
  }, 'quiet'));
}
