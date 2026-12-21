"use strict";

const layerTypes = {
  text: '文字水印', clock: '本地时间', image: '图片水印', mask: '隐私遮罩',
  box: '矩形标注', mosaic: '马赛克', blur: '区域模糊', eq: '色彩调整',
  rotate: '旋转', hflip: '水平镜像', vflip: '垂直镜像', crop: '裁剪',
  sharpen: '锐化', denoise: '降噪', dehaze: '去雾'
};
const regions = ['mask', 'box', 'crop', 'mosaic', 'blur'];
const positioned = [...regions, 'text', 'clock', 'image'];
const aligned = ['crop', 'mosaic', 'blur'];
let filterIndex = 0;
let filterEditor;

function closeFilterEditor() {
  filterEditor?.abort();
  filterEditor = undefined;
}

function filterField(output, label = '滤镜模板') {
  const choices = Object.create(null);
  choices[''] = '原画直通';
  for (const filter of config.filters) choices[filter.id] = filter.id;
  if (output.filter && !Object.hasOwn(choices, output.filter)) {
    choices[output.filter] = '模板缺失 · ' + output.filter;
  }
  return field(output, 'filter', label, {choices, hint: config.filters.length ? '' : '可在「滤镜模板」中创建。'});
}

function bindings(id) {
  const outputs = config.sources.flatMap(source => [...source.targets, ...source.rtsp_outputs, ...source.srt_outputs]);
  return outputs.filter(output => id && output.filter === id);
}

function renameFilter(filter) {
  const id = prompt('模板 ID 可使用英文字母、数字、点、下划线和连字符。关联的输出会同步更新。', filter.id);
  if (id === null || id === filter.id) return;
  if (!/^[a-zA-Z0-9._-]+$/.test(id) || config.filters.some(other => other.id === id)) {
    message('请输入有效且唯一的模板 ID。', 'error');
    return;
  }
  for (const output of bindings(filter.id)) output.filter = id;
  filter.id = id;
  changed();
  render();
}

function addFilter() {
  let n = config.filters.length + 1;
  while (config.filters.some(item => item.id === 'filter-' + n)) n++;
  filterIndex = config.filters.push({id: 'filter-' + n, layers: []}) - 1;
  changed();
  render();
}

function removeFilter(filter) {
  if (bindings(filter.id).length) {
    message('此模板仍有输出在使用，请先将关联的输出切换到其他模板或原画。', 'error');
    return;
  }
  if (!confirm('删除模板「' + filter.id + '」和全部图层？保存后生效。')) return;
  config.filters.splice(filterIndex, 1);
  filterIndex = Math.max(0, filterIndex - 1);
  changed();
  render();
}

function renderFilters() {
  const running = !$('reload').hidden;
  const title = row(element('h1', '', '滤镜模板'), button('新增模板', addFilter));
  page.append(title);
  const filter = config.filters[filterIndex];
  if (!filter) {
    panel('为输出创建处理版本', '同一台摄像机使用相同模板的输出共享一次 H.264 编码。原画直通可节省处理器和内存。');
    return;
  }
  filter.layers ||= [];
  const selector = element('select');
  selector.setAttribute('aria-label', '选择滤镜模板');
  config.filters.forEach((item, i) => selector.add(new Option(item.id, i)));
  selector.selectedIndex = filterIndex;
  selector.onchange = () => {
    filterIndex = selector.selectedIndex;
    render();
  };
  const tools = row(selector, button('修改 ID', () => renameFilter(filter)),
    button('删除模板', () => removeFilter(filter), 'quiet danger'));
  tools.classList.add('templates');
  page.append(tools);

  const source = config.sources[sourceIndex];
  if (source) {
    const camera = element('select');
    camera.setAttribute('aria-label', '预览与分配的摄像机');
    config.sources.forEach((item, i) => camera.add(new Option(item.id || '新摄像机', i)));
    camera.selectedIndex = sourceIndex;
    camera.onchange = () => {
      sourceIndex = camera.selectedIndex;
      render();
    };
    const controls = row(element('h2', '', '摄像机'), camera);
    controls.classList.add('filter-source');
    if (running && source.id && filter.id) {
      const stream = source.id + '/' + filter.id;
      controls.append(button('预览已应用效果', () => startPreview(stream)));
    }
    const player = element('section', 'panel');
    player.id = 'preview';
    player.hidden = true;
    page.append(controls, player);
  }

  filterEditor = new AbortController();
  renderLayers(filter.layers, running && source?.id, filterEditor.signal);
  const mute = toggle('静音', filter.mute, value => { filter.mute = value; });
  panel('H.264 编码', '图层处理后再缩放。宽高都填 0 保留尺寸，单边填 0 等比缩放。', mute).append(
    field(filter, 'encoder', '编码器', {choices: {'': '默认 · libx264', libx264: 'CPU · libx264', h264_nvenc: 'NVIDIA · h264_nvenc'}}),
    numberField(filter, 'bitrate_kbps', '码率（kbit/s）', 0, 200000, '32 至 200000，填 0 使用 2500'),
    numberField(filter, 'width', '输出宽度（像素）', 0, 8192, '填 0 或 16 至 8192 的偶数', 2),
    numberField(filter, 'height', '输出高度（像素）', 0, 8192, '填 0 或 16 至 8192 的偶数', 2),
    numberField(filter, 'fps', '帧率上限（fps）', 0, 120, '填 0 跟随输入'),
    numberField(filter, 'gop', '关键帧间隔（帧）', 0, 1200, '填 0 约为 2 秒'),
    numberField(filter, 'placeholder_seconds', '断流占位等待（秒）', 0, 3600, '保留配置字段。当前版本不会生成占位帧，启用前请先在测试环境验证播放器行为。')
  );
  if (source) {
    const grid = panel('分配输出 · ' + (source.id || '新摄像机'), outputCount(source) ?
      '同一摄像机的多个输出可共用模板，原画直通可节省编码开销。' : '请先为此摄像机添加 GB28181 目标或 RTSP 输出。');
    source.targets.forEach((target, i) => grid.append(filterField(target, 'GB28181 · ' + (target.id || i + 1))));
    source.rtsp_outputs.forEach((output, i) => {
      const name = Object.hasOwn(output, 'path') ? output.path || '新拉流路径' : '主动发布';
      grid.append(filterField(output, 'RTSP ' + (i + 1) + ' · ' + name));
    });
    source.srt_outputs.forEach((output, i) => {
      grid.append(filterField(output, 'SRT ' + (i + 1)));
    });
  }
  if (running) page.append(button('保存并应用全部配置', () => action('save', true), 'primary apply-all'));
}

function newLayer(type) {
  const layer = {type};
  if (regions.includes(type)) Object.assign(layer, {width: 160, height: 96});
  if (type === 'rotate') layer.angle = 90;
  return layer;
}

function renderLayers(layers, source, signal) {
  let selected = 0;
  const picker = element('select');
  picker.setAttribute('aria-label', '新图层类型');
  for (const [type, label] of Object.entries(layerTypes)) picker.add(new Option(label, type));
  const add = button('添加图层', () => {
    selected = layers.push(newLayer(picker.value)) - 1;
    changed();
    refresh();
  });
  const body = panel('图层', '自上而下依次处理，坐标以当前图层输入画面的左上角为原点。', row(picker, add));
  body.classList.add('layers');
  const list = element('div', 'layer-list');
  const editor = element('div', 'layer-editor');
  body.append(list, editor);
  const stage = positionStage(layers, source, signal);

  function move(delta) {
    const [layer] = layers.splice(selected, 1);
    selected += delta;
    layers.splice(selected, 0, layer);
    changed();
    refresh();
  }
  function refresh() {
    add.disabled = layers.length >= 32;
    list.replaceChildren();
    editor.replaceChildren();
    layers.forEach((layer, i) => {
      const name = layerTypes[layer.type] || layer.type;
      const choose = button(name, () => {
        selected = i;
        refresh();
      });
      if (i === selected) choose.setAttribute('aria-current', 'true');
      const enabled = toggle('', !layer.disabled, value => {
        layer.disabled = !value;
        refresh();
      });
      enabled.querySelector('input').setAttribute('aria-label', '启用第 ' + (i + 1) + ' 层' + name);
      list.append(row(choose, enabled));
    });
    const layer = layers[selected];
    body.classList.toggle('no-layers', !layer);
    if (!layer) {
      list.append(element('p', 'description', '当前仅转码。'));
      return;
    }
    const up = button('上移', () => move(-1));
    const down = button('下移', () => move(1));
    up.disabled = selected === 0;
    down.disabled = selected === layers.length - 1;
    const remove = button('删除', () => {
      if (!confirm('删除当前图层？保存后生效。')) return;
      layers.splice(selected, 1);
      selected = Math.max(0, Math.min(selected, layers.length - 1));
      changed();
      refresh();
    }, 'quiet danger');
    editor.append(row(element('h3', '', layerTypes[layer.type] || layer.type), row(up, down, remove)));
    const fields = element('div', 'grid');
    layerFields(fields, layer);
    if (positioned.includes(layer.type)) editor.append(stage.select(selected, fields));
    editor.append(fields);
  }
  refresh();
}

function layerFields(grid, layer) {
  const type = layer.type;
  const step = aligned.includes(type) ? 2 : 1;
  if (positioned.includes(type)) {
    grid.append(numberField(layer, 'x', '水平位置 X', 0, 8192, '', step),
      numberField(layer, 'y', '垂直位置 Y', 0, 8192, '', step));
  }
  if (regions.includes(type) || type === 'image') {
    const min = type === 'image' ? 0 : 2;
    const hint = type === 'image' ? '填 0 自动计算' : '';
    grid.append(numberField(layer, 'width', '宽度（像素）', min, 8192, hint, step),
      numberField(layer, 'height', '高度（像素）', min, 8192, hint, step));
  }
  if (type === 'text') {
    grid.append(field(layer, 'text', '文字内容', {wide: true, multiline: true, hint: '最多 1024 字节。与动态文本文件二选一。'}),
      field(layer, 'file', '动态文本文件', {wide: true, placeholder: 'status.txt', hint: '填写 STREAMBRIDGE_ASSETS 目录内的 .txt 文件名。'}));
  } else if (type === 'image') {
    grid.append(field(layer, 'file', '图片文件', {wide: true, placeholder: 'logo.png', hint: '填写 STREAMBRIDGE_ASSETS 目录内的 PNG 或 JPEG 文件名。'}));
  } else if (type === 'rotate') {
    grid.append(field(layer, 'angle', '顺时针角度', {wide: true, choices: {90: '90°', 180: '180°', 270: '270°'}, integer: true}));
  } else if (type === 'eq') {
    for (const [key, label] of Object.entries({brightness: '亮度', contrast: '对比度', saturation: '饱和度'})) {
      grid.append(numberField(layer, key, label, -1, 1, '−1 到 1，填 0 保留原值', 'any'));
    }
  }
  const size = {text: ['字号', 256, 24], clock: ['字号', 256, 24], box: ['线宽', 64, 3],
    mosaic: ['方格边长', 128, 16], blur: ['模糊半径', 64, 8]}[type];
  if (size) grid.append(numberField(layer, 'size', size[0] + '（像素）', 0, size[1], '填 0 使用 ' + size[2]));
  const color = {text: '#ffffff', clock: '#ffffff', box: '#ff0000', mask: '#000000'}[type];
  if (color) {
    const picker = field(layer, 'color', '颜色');
    const input = picker.querySelector('input');
    input.type = 'color';
    input.value = layer.color || color;
    grid.append(picker);
  }
}

// Layers use pixels before the final encoder scale. Only geometry preceding
// the selected layer affects its coordinate system.
function layerGeometry(layers, selected, width, height) {
  let transform = new DOMMatrix();
  for (let i = 0; i < selected; i++) {
    const layer = layers[i];
    if (layer.disabled) continue;
    const next = new DOMMatrix();
    if (layer.type === 'crop') {
      if (!(layer.width > 0 && layer.height > 0)) continue;
      next.translateSelf(-(layer.x || 0), -(layer.y || 0));
      width = layer.width;
      height = layer.height;
    } else if (layer.type === 'rotate') {
      if (layer.angle === 90) next.translateSelf(height, 0);
      if (layer.angle === 180) next.translateSelf(width, height);
      if (layer.angle === 270) next.translateSelf(0, width);
      next.rotateSelf(layer.angle);
      if (layer.angle !== 180) [width, height] = [height, width];
    } else if (layer.type === 'hflip') {
      next.translateSelf(width, 0).scaleSelf(-1, 1);
    } else if (layer.type === 'vflip') {
      next.translateSelf(0, height).scaleSelf(1, -1);
    }
    transform = next.multiply(transform);
  }
  return {width, height, transform};
}

function positionStage(layers, source, signal) {
  let selected, geometry, fields, image, grabOffset;
  const stage = element('div', 'stage');
  const canvas = element('canvas');
  const context = canvas.getContext('2d', {alpha: false});
  const dimensions = element('small');
  const help = element('p', 'description');
  const tools = row(dimensions);
  stage.append(tools, canvas, help);
  canvas.setAttribute('aria-label', '拖动当前图层，也可在下方输入像素坐标');

  function clearImage() {
    image?.close();
    image = undefined;
  }
  signal.addEventListener('abort', clearImage);
  if (source) {
    const capture = button('抓取原画定位', async () => {
      if (image) {
        clearImage();
        capture.textContent = '抓取原画定位';
        update();
        return;
      }
      capture.disabled = true;
      capture.textContent = '等待原画…';
      try {
        const blob = await request('snapshot?source=' + encodeURIComponent(source), signal);
        const bitmap = await createImageBitmap(blob);
        if (signal.aborted) return bitmap.close();
        image = bitmap;
        update();
      } catch (error) {
        if (signal.aborted) return;
        if (error.status === 401) lock('编辑码已失效，请重新登录。');
        else help.textContent = error.message || '读取截图失败，请检查 FFmpeg 和摄像机连接。';
      } finally {
        capture.disabled = false;
        capture.textContent = image ? '清除原画' : '抓取原画定位';
      }
    });
    tools.append(capture);
  }

  function update() {
    if (!layers[selected]) return;
    geometry = layerGeometry(layers, selected, image?.width || 1920, image?.height || 1080);
    const {width, height} = geometry;
    const scale = Math.min(960 / width, 540 / height);
    canvas.width = Math.max(1, Math.round(width * scale));
    canvas.height = Math.max(1, Math.round(height * scale));
    dimensions.textContent = (image ? '原画定位' : '参考网格') + ' · ' + width + ' × ' + height;
    draw();
  }

  function draw() {
    const layer = layers[selected];
    const {width, height, transform} = geometry;
    context.resetTransform();
    context.fillStyle = '#102431';
    context.fillRect(0, 0, canvas.width, canvas.height);
    context.scale(canvas.width / width, canvas.height / height);
    context.save();
    if (image) {
      context.transform(transform.a, transform.b, transform.c, transform.d, transform.e, transform.f);
      context.drawImage(image, 0, 0);
    } else {
      context.beginPath();
      for (let i = 1; i < 8; i++) {
        context.moveTo(width * i / 8, 0);
        context.lineTo(width * i / 8, height);
        context.moveTo(0, height * i / 8);
        context.lineTo(width, height * i / 8);
      }
      context.strokeStyle = '#2c4655';
      context.lineWidth = width / canvas.width;
      context.stroke();
    }
    context.restore();
    const {x = 0, y = 0, type} = layer;
    const w = layer.width || 0, h = layer.height || 0;
    context.save();
    context.translate(x, y);
    if (type === 'text' || type === 'clock') {
      const size = layer.size || 24;
      const text = type === 'clock' ? new Date().toLocaleString('zh-CN') : layer.text || layer.file || '文字';
      context.font = size + 'px sans-serif';
      context.fillStyle = layer.color || 'white';
      context.textBaseline = 'top';
      text.split('\n').forEach((line, i) => context.fillText(line, 0, size * i));
    } else if (type === 'mask') {
      context.fillStyle = layer.color || 'black';
      context.fillRect(0, 0, w, h);
    }
    const unit = width / canvas.width;
    context.strokeStyle = '#5cf2db';
    context.lineWidth = 3 * unit;
    context.shadowColor = '#000';
    context.shadowBlur = 4;
    if (w && h) context.strokeRect(0, 0, w, h);
    context.beginPath();
    context.arc(0, 0, 8 * unit, 0, Math.PI * 2);
    context.stroke();
    context.restore();
    const overflow = regions.includes(type) && (x + w > width || y + h > height);
    help.textContent = overflow ? '区域超出底图，请调整位置或尺寸。' : '拖动定位图层左上角。底图仅用于定位，实际效果以应用后的预览为准。';
    help.classList.toggle('danger', overflow);
  }

  function point(event) {
    const rect = canvas.getBoundingClientRect();
    return {x: (event.clientX - rect.left) * geometry.width / rect.width,
      y: (event.clientY - rect.top) * geometry.height / rect.height};
  }
  function drag(event) {
    if (!canvas.hasPointerCapture(event.pointerId) || !grabOffset) return;
    const layer = layers[selected];
    const step = aligned.includes(layer.type) ? 2 : 1;
    const snap = (value, max) => Math.max(0, Math.min(Math.floor(max / step), Math.round(value / step))) * step;
    const pos = point(event);
    const inputs = fields.querySelectorAll('input');
    const x = snap(pos.x - grabOffset.x, geometry.width - (layer.width || 1));
    const y = snap(pos.y - grabOffset.y, geometry.height - (layer.height || 1));
    if (x === layer.x && y === layer.y) return;
    inputs[0].value = layer.x = x;
    inputs[1].value = layer.y = y;
    changed();
    draw();
  }
  canvas.onpointerdown = event => {
    if (!event.isPrimary || event.button !== 0) return;
    canvas.setPointerCapture(event.pointerId);
    const layer = layers[selected];
    const pos = point(event);
    const x = pos.x - (layer.x || 0), y = pos.y - (layer.y || 0);
    const inside = x >= 0 && x < layer.width && y >= 0 && y < layer.height;
    grabOffset = inside ? {x, y} : {x: 0, y: 0};
    drag(event);
  };
  canvas.onpointermove = drag;
  canvas.onlostpointercapture = () => { grabOffset = undefined; };
  return {
    select(index, grid) {
      selected = index;
      fields = grid;
      fields.oninput = draw;
      update();
      return stage;
    }
  };
}
