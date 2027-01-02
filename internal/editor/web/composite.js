'use strict';

function directIDs() {
  return config.sources.filter(item => item.id && !item.composite && item.virtual_source?.clock !== 'viewer').map(item => item.id);
}

function addComposite() {
  closeMenus();
  const ids = [...new Set(directIDs())];
  if (!ids.length) {
    message('请先添加摄像机或共享进度的直播频道，并填写来源 ID。', 'error');
    notice.scrollIntoView({block: 'nearest'});
    return;
  }
  createCompositeDraft([ids[0], ids[1] || ids[0]], [{}, {}]);
}

function createCompositeDraft(sources, transforms, {layout = 'grid', disabled = false} = {}) {
  let number = 1;
  while (config.sources.some(source => source.id === 'grid-' + number)) number++;
  const composite = {sources, tile_transforms: transforms, layout, columns: 2, width: 1280, height: 720, fps: 10, bitrate_kbps: 1500};
  if (layout === 'free') activeTiles.set(composite, 1);
  const index = config.sources.push(newSource({id: 'grid-' + number, composite, disabled, on_demand: true})) - 1;
  changed();
  navigate('source', index);
}

// Remember masks for cameras temporarily removed from this draft. The weak key
// lets a discarded or reloaded draft release all its camera references.
const compositeMasks = new WeakMap();
const activeTiles = new WeakMap();

function compositePresets(tile, masksFor) {
  const crop = (x, y) => ({crop_x_percent: x, crop_y_percent: y, crop_width_percent: 50, crop_height_percent: 50});
  const presets = [
    ['全景与中心细节', [{}, crop(25, 25)]],
    ['全景与三个细节', [{}, crop(0, 25), crop(25, 25), crop(50, 25)]],
    ['画中画', [{}, {...crop(25, 25), x_percent: 65, y_percent: 65, width_percent: 32, height_percent: 32}], 'free'],
    ['原画与增强对照', [{}, {contrast: 0.15, saturation: 0.12}]],
    ['实时与 5 秒前', [{}, {delay_seconds: 5}]],
    ['四个独立视角', [crop(0, 0), crop(50, 0), crop(0, 50), crop(50, 50)]]
  ];
  const picker = element('select');
  picker.setAttribute('aria-label', '同源布局预设');
  picker.add(new Option('选择同源布局…', ''));
  presets.forEach(([name], i) => picker.add(new Option(name, i)));
  const apply = button('套用布局', async () => {
    if (!picker.value) return;
    const [name, views, layout = 'grid'] = presets[Number(picker.value)];
    const id = tile.sources[0];
    const resetAudio = tile.audio_source && tile.audio_source !== id;
    if (!await confirmAction('套用同源布局', '使用首个机位「' + id + '」创建“' + name + '”，替换当前画格和裁剪设置，保留这台摄像机的全部遮罩。' +
        (resetAudio ? '原音频来源将移除，改为静音。' : ''), '套用布局', false)) return;
    const masks = masksFor(id);
    tile.layout = layout;
    tile.columns = 2;
    tile.sources = views.map(() => id);
    tile.tile_transforms = views.map(view => ({...view, privacy_masks: masks}));
    if (resetAudio) delete tile.audio_source;
    activeTiles.set(tile, 1);
    changed();
    render();
  });
  apply.disabled = true;
  picker.onchange = () => { apply.disabled = !picker.value; };
  const controls = row(picker, apply);
  controls.classList.add('composite-presets', 'wide');
  return controls;
}

function compositePlan(tile, grid, views) {
  const section = element('div', 'composite-plan wide');
  const layout = element('div', 'composite-outline');
  const tabs = element('div', 'composite-tabs');
  tabs.setAttribute('role', 'group');
  tabs.setAttribute('aria-label', '画格属性');
  if (views.length) views[0].parentElement.before(tabs);
  function activate(index) {
    activeTiles.set(tile, index);
    views.forEach((view, i) => {
      view.parentElement.hidden = i !== index;
      layout.children[i].setAttribute('aria-pressed', String(i === index));
      tabs.children[i].setAttribute('aria-pressed', String(i === index));
    });
  }
  layout.setAttribute('role', 'group');
  layout.setAttribute('aria-label', '拼接画格示意');
  const free = tile.layout === 'free';
  const explanation = element('div', 'composite-help');
  const cost = element('strong');
  explanation.append(cost, element('small', '', free ? '拖动画格或用方向键微调。后面的画格覆盖前面的画格。' : '点选画格调整裁剪和颜色。切换到自由布局后可拖动位置。'));
  const note = element('small');
  explanation.append(note);
  section.append(layout, explanation);
  grid.append(section);
  function update() {
    const columns = Math.max(1, tile.columns || 2);
    const rows = Math.ceil(tile.sources.length / columns);
    const width = tile.width || 1280;
    const height = tile.height || 720;
    layout.style.aspectRatio = width + ' / ' + height;
    const cameras = new Set(tile.sources).size;
    const tracks = new Set(tile.sources.map((id, i) => id + ':' + (tile.tile_transforms[i].delay_seconds || 0))).size;
    cost.textContent = cameras + ' 路输入 · ' + tracks + ' 个解码视角 · 1 路编码';
    let text = (width * height * (tile.fps || 10) / 1e6).toFixed(1) + ' 百万像素/秒';
    if (tracks > cameras) text += '。历史画面需要额外解码和缓冲。';
    else if (cameras === 1 && tile.tile_transforms.every(view => !view.rotation && !view.mirror_horizontal && !view.mirror_vertical &&
        !view.brightness && !view.contrast && !view.saturation && (view.crop_width_percent || 100) === 100 && (view.crop_height_percent || 100) === 100)) {
      text += '。当前画格内容相同，可套用细节放大或对照布局。';
    }
    note.textContent = text;
    tile.tile_transforms.forEach((view, i) => {
      const block = layout.children[i];
      block.style.width = (free ? view.width_percent || 100 : 100 / columns) + '%';
      block.style.height = (free ? view.height_percent || 100 : 100 / rows) + '%';
      block.style.left = (free ? view.x_percent || 0 : (i % columns) * 100 / columns) + '%';
      block.style.top = (free ? view.y_percent || 0 : Math.floor(i / columns) * 100 / rows) + '%';
    });
  }
  views.forEach((fields, i) => {
    const view = tile.tile_transforms[i];
    const tab = button('画格 ' + (i + 1), () => activate(i));
    tabs.append(tab);
    fields.addEventListener('invalid', () => activate(i), true);
    fields.addEventListener('focusin', () => activate(i));
    let drag;
    let moved = false;
    const block = button(String(i + 1), event => {
      if (event.detail && moved) return;
      activate(i);
      fields.querySelector('[data-field=crop_x_percent]').focus();
    });
    block.setAttribute('aria-label', '定位画格 ' + (i + 1) + ' · ' + tile.sources[i]);
    layout.append(block);
    if (!free) return;
    block.className = 'movable';
    function move(x, y) {
      x = Math.max(0, Math.min(Math.round(x), 100 - (view.width_percent || 100)));
      y = Math.max(0, Math.min(Math.round(y), 100 - (view.height_percent || 100)));
      if (x === (view.x_percent || 0) && y === (view.y_percent || 0)) return;
      moved = true;
      view.x_percent = x;
      view.y_percent = y;
      fields.querySelector('[data-field=x_percent]').value = x;
      fields.querySelector('[data-field=y_percent]').value = y;
      update();
      changed();
    }
    block.onpointerdown = event => {
      if (!event.isPrimary || event.button !== 0) return;
      activate(i);
      moved = false;
      drag = {x: event.clientX, y: event.clientY, left: view.x_percent || 0, top: view.y_percent || 0};
      block.setPointerCapture(event.pointerId);
    };
    block.onlostpointercapture = () => { drag = undefined; };
    block.onpointermove = event => {
      if (!drag || !block.hasPointerCapture(event.pointerId)) return;
      move(drag.left + (event.clientX - drag.x) * 100 / layout.clientWidth, drag.top + (event.clientY - drag.y) * 100 / layout.clientHeight);
    };
    block.onkeydown = event => {
      const offset = {ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1]}[event.key];
      if (!offset) return;
      event.preventDefault();
      activate(i);
      move((view.x_percent || 0) + offset[0], (view.y_percent || 0) + offset[1]);
    };
  });
  activate(Math.min(views.length - 1, activeTiles.get(tile) || 0));
  update();
  return {update, activate};
}

function renderComposite(source) {
  const tile = source.composite;
  if (!Array.isArray(tile.sources)) tile.sources = [];
  if (!Array.isArray(tile.tile_transforms)) tile.tile_transforms = tile.sources.map(() => ({}));
  while (tile.tile_transforms.length < tile.sources.length) tile.tile_transforms.push({});
  tile.tile_transforms.length = tile.sources.length;
  const ids = directIDs();
  const extra = ids.find(id => !tile.sources.includes(id));
  if (!compositeMasks.has(tile)) compositeMasks.set(tile, new Map());
  const masksByID = compositeMasks.get(tile);
  for (const id of new Set(tile.sources)) {
    masksByID.set(id, tile.tile_transforms[tile.sources.indexOf(id)]?.privacy_masks || []);
  }
  const masksFor = id => masksByID.get(id) || [];
  const add = button('添加机位', () => {
    const id = extra || ids[0];
    const masks = masksFor(id);
    tile.sources.push(id);
    activeTiles.set(tile, tile.sources.length - 1);
    tile.tile_transforms.push(tile.layout === 'free' ? {width_percent: 32, height_percent: 32, privacy_masks: masks} : {privacy_masks: masks});
    changed();
    render();
  });
  add.disabled = tile.sources.length >= 4 || ids.length === 0;
  const grid = panel('画面排列', '选择 2 至 4 个画格。同一摄像机可重复使用，遮罩在裁剪前统一生效。', add);
  const views = [];
  grid.append(sourceIdField(source), field(tile, 'layout', '布局', {choices: {grid: '网格', free: '自由布局'}, initial: 'grid'}));
  grid.querySelector('[data-field="layout"]').addEventListener('change', () => {
    if (tile.layout === 'free' && tile.tile_transforms.every(view => !view.width_percent && !view.height_percent && !view.x_percent && !view.y_percent)) {
      const columns = Math.max(1, tile.columns || 2);
      const rows = Math.ceil(tile.sources.length / columns);
      tile.tile_transforms.forEach((view, index) => {
        const x = index % columns;
        const y = Math.floor(index / columns);
        view.x_percent = Math.round(100 * x / columns);
        view.y_percent = Math.round(100 * y / rows);
        view.width_percent = Math.round(100 * (x + 1) / columns) - view.x_percent;
        view.height_percent = Math.round(100 * (y + 1) / rows) - view.y_percent;
      });
    }
    render();
  });
  if (tile.layout !== 'free') grid.append(numberField(tile, 'columns', '每行列数', 0, tile.sources.length, '填 0 使用 2 列'));
  const audioChoices = {'': '静音（默认）'};
  for (const id of new Set(tile.sources)) audioChoices[id] = id;
  grid.append(field(tile, 'audio_source', 'G.711 音频来源', {
    choices: audioChoices, hint: '只透传所选来源的 G.711 A/μ-law 和原始 PTS。其他画面格静音，不进行混音。重新连接后随该来源恢复。'
  }));
  grid.append(compositePresets(tile, masksFor));
  tile.sources.forEach((id, index) => {
    const transform = tile.tile_transforms[index];
    const select = element('select');
    select.setAttribute('aria-label', '机位 ' + (index + 1));
    if (!ids.includes(id)) select.add(new Option('来源缺失 · ' + id, id));
    for (const name of ids) select.add(new Option(name, name));
    select.value = id;
    select.onchange = () => {
      const previous = tile.sources[index];
      transform.privacy_masks = masksFor(select.value);
      tile.sources[index] = select.value;
      activeTiles.set(tile, index);
      if (tile.audio_source === previous && !tile.sources.includes(previous)) delete tile.audio_source;
      changed();
      render();
    };
    const remove = button('移除', async () => {
      if (!await confirmAction('移除画格', '移除画格 ' + (index + 1) + ' 的来源与裁剪设置？', '移除画格')) return;
      const previous = tile.sources[index];
      tile.sources.splice(index, 1);
      tile.tile_transforms.splice(index, 1);
      if (tile.audio_source === previous && !tile.sources.includes(previous)) delete tile.audio_source;
      if (tile.columns > tile.sources.length) tile.columns = tile.sources.length;
      changed();
      render();
    }, 'quiet danger');
    remove.disabled = tile.sources.length <= 2;
    const controls = row(element('small', '', '机位 ' + (index + 1)), select, remove);
    controls.classList.add('composite-source');
    const move = delta => {
      for (const list of [tile.sources, tile.tile_transforms]) {
        [list[index], list[index + delta]] = [list[index + delta], list[index]];
      }
      activeTiles.set(tile, index + delta);
      changed();
      render();
    };
    const copy = () => {
      if (tile.sources.length >= 4) return;
      tile.sources.push(id);
      const copy = structuredClone(transform);
      copy.privacy_masks = masksFor(id);
      tile.tile_transforms.push(copy);
      activeTiles.set(tile, tile.sources.length - 1);
      changed();
      render();
    };
    controls.append(objectMenu(controls, '画格 ' + (index + 1), () => [
      {label: '更换来源', run: () => select.focus()},
      {label: '调整裁剪', run: () => { plan.activate(index); view.querySelector('[data-field=crop_x_percent]').focus(); }},
      {label: '复制画格', run: copy, disabled: tile.sources.length >= 4},
      {label: '向前移动', run: () => move(-1), disabled: index === 0},
      {label: '向后移动', run: () => move(1), disabled: index === tile.sources.length - 1},
      {label: '移除画格', run: () => remove.click(), disabled: remove.disabled, danger: true}
    ]));
    grid.append(controls);
    const view = panel('画格 ' + (index + 1) + ' · ' + id, '裁剪为输入画面的百分比，坐标从左上角起算，坐标加尺寸不可超过 100%。先裁剪，再顺时针旋转和镜像，最后缩放到画格。');
    views.push(view);
    view.classList.add('composite-tile');
    if (tile.layout === 'free') view.append(
      field(transform, 'x_percent', '画布左侧（%）', {min: 0, max: 95, initial: 0}),
      field(transform, 'y_percent', '画布顶部（%）', {min: 0, max: 95, initial: 0}),
      field(transform, 'width_percent', '画格宽度（%）', {min: 5, max: 100, initial: 100}),
      field(transform, 'height_percent', '画格高度（%）', {min: 5, max: 100, initial: 100})
    );
    view.append(numberField(transform, 'delay_seconds', '视频历史偏移（秒）', 0, 60, '填 0 使用实时画面。音频仍为实时。'));
    view.append(
      field(transform, 'crop_x_percent', '裁剪左边界（%）', {min: 0, max: 100, initial: 0, hint: '坐标加裁剪宽度不超过 100%'}),
      field(transform, 'crop_y_percent', '裁剪上边界（%）', {min: 0, max: 100, initial: 0, hint: '坐标加裁剪高度不超过 100%'}),
      field(transform, 'crop_width_percent', '裁剪宽度（%）', {min: 25, max: 100, initial: 100}),
      field(transform, 'crop_height_percent', '裁剪高度（%）', {min: 25, max: 100, initial: 100}),
      field(transform, 'scale_percent', '画格缩放（%）', {min: 25, max: 100, initial: 100, hint: '缩小后在画格内居中留边，放大细节请配合裁剪'}),
      field(transform, 'rotation', '顺时针旋转（°）', {min: 0, max: 270, step: 90, initial: 0}),
      field(transform, 'brightness', '亮度调整', {min: -1, max: 1, step: 0.01, initial: 0}),
      field(transform, 'contrast', '对比度调整', {min: -1, max: 1, step: 0.01, initial: 0}),
      field(transform, 'saturation', '饱和度调整', {min: -1, max: 1, step: 0.01, initial: 0}),
      toggle('水平镜像', Boolean(transform.mirror_horizontal), enabled => { transform.mirror_horizontal = enabled; }),
      toggle('垂直镜像', Boolean(transform.mirror_vertical), enabled => { transform.mirror_vertical = enabled; })
    );
  });
  const plan = compositePlan(tile, grid, views);
  for (const control of [grid, ...views]) control.addEventListener('input', plan.update);
  for (const id of new Set(tile.sources)) {
    const masks = masksFor(id);
    const update = () => {
      tile.sources.forEach((sourceID, index) => {
        if (sourceID === id) tile.tile_transforms[index].privacy_masks = masks;
      });
      changed();
      render();
    };
    const addMask = button('添加遮罩', () => {
      masks.push({x_percent: 0, y_percent: 0, width_percent: 20, height_percent: 20});
      update();
    });
    addMask.disabled = masks.length >= 8;
    const privacy = panel('隐私遮罩 · ' + id, '遮罩坐标以原始输入画面为基准，在裁剪之前应用。同一摄像机的所有画格共用这些遮罩。', addMask);
    for (const [index, mask] of masks.entries()) {
      const remove = button('移除遮罩', async () => {
        if (!await confirmAction('移除隐私遮罩', '确认移除此区域的遮罩？应用后该区域将恢复可见。', '移除遮罩')) return;
        masks.splice(index, 1);
        update();
      }, 'quiet danger');
      const fields = panel('区域 ' + (index + 1), '', remove, subpanelHost(privacy));
      for (const [key, label, minimum] of [
        ['x_percent', '左侧（%）', 0], ['y_percent', '顶部（%）', 0],
        ['width_percent', '宽度（%）', 1], ['height_percent', '高度（%）', 1]
      ]) {
        const control = numberField(mask, key, label, minimum, 100);
        control.addEventListener('input', () => {
          tile.sources.forEach((sourceID, i) => {
            if (sourceID === id) tile.tile_transforms[i].privacy_masks = masks;
          });
        });
        fields.append(control);
      }
    }
  }
  const output = panel('拼接输出', '按需启动一个 FFmpeg 进程，共享一路 H.264 视频。画面宽高取偶数且最多 1920 × 1080，帧率最高 30 fps，组合上限 62.2 百万像素/秒。默认 1280 × 720、10 fps 约 9.2 百万像素/秒。');
  output.addEventListener('input', plan.update);
  output.append(
    numberField(tile, 'width', '画面宽度', 0, 1920, '最小 64，填 0 使用 1280', 2),
    numberField(tile, 'height', '画面高度', 0, 1920, '最小 64，填 0 使用 720', 2),
    numberField(tile, 'fps', '帧率（fps）', 0, 30, '填 0 使用 10'),
    numberField(tile, 'bitrate_kbps', '码率（kbit/s）', 0, 20000, '最小 64，填 0 使用 1500')
  );
}
