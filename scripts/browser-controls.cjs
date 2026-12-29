'use strict';

const assert = require('node:assert/strict');

// The native checkbox can be checked even if an inspector style has pushed
// its pseudo-element outside the track. Check the rendered box in both states.
async function checkControlGeometry(page, requireSwitch = false) {
  const result = await page.evaluate(() => {
    const errors = [];
    let switches = 0;
    for (const node of document.querySelectorAll('.switch input, .weekday-option input')) {
      if (!node.getClientRects().length) continue;
      const style = getComputedStyle(node);
      const label = node.getAttribute('aria-label') || node.parentElement.textContent.trim();
      const box = node.getBoundingClientRect();
      if (node.closest('.weekday-option')) {
        if (box.width !== 16 || box.height !== 16 || style.padding !== '0px') errors.push({label, weekday: style.padding});
        continue;
      }
      switches++;
      const knob = getComputedStyle(node, '::before');
      const offset = knob.transform === 'none' ? 0 : new DOMMatrix(knob.transform).m41;
      const x = parseFloat(style.paddingLeft) + offset;
      const y = parseFloat(style.paddingTop);
      if (box.width !== 38 || box.height !== 22 || knob.width !== '16px' || knob.height !== '16px' ||
          x !== (node.checked ? 19 : 3) || y !== 3 || style.padding !== '3px') {
        errors.push({label, checked: node.checked, x, y, width: box.width, height: box.height});
      }
    }
    return {errors, switches};
  });
  if (requireSwitch) assert.ok(result.switches > 0, 'expected at least one visible switch');
  assert.deepEqual(result.errors, []);
}

async function acceptAction(page, title = '') {
  const dialog = page.locator('dialog.action-dialog[open]');
  await dialog.waitFor();
  if (title) assert.equal(await dialog.locator('h2').innerText(), title);
  assert.ok(await dialog.evaluate(node => node.contains(document.activeElement) && node.scrollWidth <= node.clientWidth));
  await dialog.locator('button[type=submit]').click();
  await dialog.waitFor({state: 'detached'});
}

module.exports = {checkControlGeometry, acceptAction};
