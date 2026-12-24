"use strict";

let brandingRevision = '';
let brandingLogo;
let brandingRequest;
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
  brandingRequest = undefined;
  if (brandingLogo) URL.revokeObjectURL(brandingLogo);
  brandingLogo = undefined;
  brandingRevision = '';
  applyBranding({});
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
    field(settings, 'logo_file', 'Logo 素材文件', {placeholder: 'logo.png'}),
    field(settings, 'theme', '默认主题', {choices: {'': '沿用浏览器选择', system: '跟随系统', light: '浅色', dark: '深色'}})
  );
  fields.append(button('预览品牌设置', () => {
    if (settings.accent && !/^#[0-9a-f]{6}$/i.test(settings.accent)) {
      message('品牌色需要使用 #RRGGBB。', 'error');
      return;
    }
    applyBranding(settings);
    message('品牌预览已显示。保存配置后保留到下一次登录。');
  }, 'quiet'));
}
