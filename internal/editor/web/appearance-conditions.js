'use strict';

const appearanceConditionMaxDepth = 4;
const appearanceConditionMaxNodes = 16;

function appearanceConditionShape(condition) {
  const keys = new Set();
  let count = 0;
  function depth(node) {
    count++;
    if (node.key) keys.add(node.key);
    const children = node.all || node.any || (node.not ? [node.not] : []);
    return 1 + Math.max(0, ...children.map(depth));
  }
  return {depth: depth(condition), count, keys};
}

function openAppearanceReference(index, kind, scene, layerIndex, ruleID, binding) {
  if (layerIndex != null) openLayerReference(index, kind, scene, layerIndex);
  else if (kind === 'director') {
    directorFilterID = config.filters[index].id;
    directorSceneID = scene.id;
    directorInspector = 'scene';
    navigate('director', sourceIndex);
  } else {
    filterIndex = index;
    sceneIndex = -1;
    navigate('filters', sourceIndex);
  }
  const editor = [...page.querySelectorAll('.appearance-editor')].find(details =>
    details.querySelector('[data-field=id]')?.value === ruleID);
  if (!editor) return message('请先解锁图层，再查看出现规则。');
  editor.open = true;
  const field = [...editor.querySelectorAll('[data-field=key]')].find(input => input.value === binding);
  field?.focus();
}

function appearanceConditionEditor(rule, edit) {
  const root = element('div', 'appearance-conditions wide');
  const {count} = appearanceConditionShape(rule.variable);
  const limit = '每条规则最多 4 层、16 项，包含条件组和取反。';
  const header = row(element('strong', '', '变量条件'), element('small', '', count + ' / 16 项'));
  header.title = limit;
  const fresh = () => ({key: 'business:', operator: 'exists'});
  const focus = path => '[data-condition-path="' + path + '"] :is(input,select,button):not(:disabled)';
  function action(label, handler, available = true) {
    const control = button(label, handler, 'quiet');
    control.disabled = !available;
    if (!available) control.title = limit;
    return control;
  }

  function comparison(node) {
    const fields = element('div', 'appearance-comparison');
    const variable = field(node, 'key', '变量引用', {required: true, placeholder: 'business:temperature'});
    const key = variable.querySelector('input');
    const open = action('查看变量', () => openVariable(node.key));
    const checkKey = () => {
      const match = /^(web|camera|business):([^\p{Cc}]+)$/u.exec(node.key);
      const valid = match && new TextEncoder().encode(match[2]).length <= 128;
      open.disabled = !valid || !variablesEnabled;
      key.setCustomValidity(valid ? '' : '请填写命名空间和变量名，例如 business:temperature。');
    };
    key.addEventListener('input', checkKey);
    checkKey();
    const op = field(node, 'operator', '判断条件', {choices: appearanceOperators});
    const value = field(node, 'value', '比较值');
    const input = value.querySelector('input');
    const checkValue = () => {
      const numeric = ['gt', 'ge', 'lt', 'le'].includes(node.operator);
      const text = input.value;
      const number = /^-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[eE][+-]?0*\d{1,2})?$/.test(text);
      fields.classList.toggle('long-value', text.length > 8);
      input.required = numeric;
      input.placeholder = numeric ? 'JSON 数字' : '文本或值';
      input.setCustomValidity(numeric && (!number || text.length > 64) ? '请填写最多 64 字节的 JSON 数字，指数绝对值不超过 99。' :
        new TextEncoder().encode(text).length > 256 ? '比较值不能超过 256 字节。' : '');
    };
    const showValue = () => {
      value.hidden = node.operator === 'exists';
      checkValue();
    };
    op.addEventListener('input', () => {
      if (node.operator === 'exists') {
        delete node.value;
        input.value = '';
      }
      showValue();
    });
    input.addEventListener('input', checkValue);
    showValue();
    fields.append(variable, open, op, value);
    return fields;
  }

  function branch(node, replace, path, level, remove) {
    const block = element('div', 'appearance-condition');
    block.dataset.conditionPath = path;
    const terms = node.all || node.any;
    const controls = element('div', 'appearance-condition-actions');
    if (node.not) {
      const undo = action('取消取反', () => edit(() => replace(node.not), focus(path)));
      const invert = row(element('strong', '', '以下条件取反'), undo);
      invert.classList.add('appearance-not');
      block.append(invert, branch(node.not, replaceChild => {node.not = replaceChild;}, path + '-n', level + 1));
    } else {
      const canNest = level - 1 + appearanceConditionShape(node).depth < appearanceConditionMaxDepth;
      if (terms) {
        const join = element('select');
        join.setAttribute('aria-label', '条件组合方式');
        join.dataset.field = 'condition_join';
        join.add(new Option('全部满足 · ALL', 'all'));
        join.add(new Option('任一满足 · ANY', 'any'));
        join.value = node.all ? 'all' : 'any';
        join.onchange = () => edit(() => replace({[join.value]: terms}), focus(path));
        block.append(join);
        terms.forEach((term, index) => {
          const child = path + '-' + index;
          const drop = () => edit(() => {
            terms.splice(index, 1);
            if (terms.length === 1) replace(terms[0]);
          }, focus(path));
          block.append(branch(term, value => { terms[index] = value; }, child, level + 1, terms.length > 1 ? drop : undefined));
        });
        controls.append(action('添加条件', () => edit(() => terms.push(fresh()), focus(path + '-' + terms.length)), count < appearanceConditionMaxNodes));
        if (terms.length === 1) controls.append(action('移除分组', () => edit(() => replace(terms[0]), focus(path))));
      } else {
        block.append(comparison(node));
        controls.append(action('组合条件', () => edit(() => replace({all: [node, fresh()]}), focus(path + '-1')),
          canNest && count + 2 <= appearanceConditionMaxNodes));
      }
      controls.append(action('取反', () => edit(() => replace({not: node}), focus(path)), canNest && count < appearanceConditionMaxNodes));
    }
    if (remove) {
      const drop = action('移除', async () => {
        if (await confirmAction('移除条件', '将移除此条件和其中的所有子条件。', '移除') && block.isConnected) remove();
      });
      drop.classList.add('danger');
      controls.append(drop);
    }
    if (controls.childElementCount) block.append(controls);
    return block;
  }
  root.append(header, branch(rule.variable, value => {rule.variable = value;}, 'root', 1),
    element('small', '', '最多 4 层。缺失、过期或类型不符的值，取反后仍为未知。'));
  return root;
}

function appearanceSampleFields(rule, grid, values) {
  const controls = element('div', 'wide appearance-samples');
  grid.append(controls);
  function refresh() {
    const labels = [];
    const keys = appearanceConditionShape(rule.variable).keys;
    for (const key of values.keys()) if (!keys.has(key)) values.delete(key);
    for (const key of keys) {
      const input = values.get(key) || element('input');
      input.placeholder = '例如 30 或 "online"';
      input.autocomplete = 'off';
      input.spellcheck = false;
      values.set(key, input);
      const label = element('label');
      label.append(element('span', '', rule.variable.key ? '模拟变量 JSON' : key), input);
      labels.push(label);
    }
    controls.replaceChildren(...labels, element('small', '', '按 JSON 格式输入，留空模拟变量缺失或已过期。'));
  }
  refresh();
  return {refresh, payload() {
    const samples = [];
    for (const [key, input] of values) {
      const literal = input.value.trim();
      if (!literal) continue;
      try {
        JSON.parse(literal);
      } catch {
        input.focus();
        throw new Error('请为 ' + key + ' 填写有效 JSON。');
      }
      // Preserve exact numeric literals, including integers larger than 2^53.
      if (rule.variable.key) return ',"variable":' + literal;
      samples.push(JSON.stringify(key) + ':' + literal);
    }
    return samples.length ? ',"variables":{' + samples.join(',') + '}' : '';
  }};
}
