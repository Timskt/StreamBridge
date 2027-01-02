'use strict';

let dismissActionDialog;
let dismissObjectMenu;

function element(tag, className = '', text = '') {
  const node = document.createElement(tag);
  node.className = className;
  node.textContent = text;
  return node;
}

function button(text, onClick, className = '') {
  const node = element('button', className, text);
  node.type = 'button';
  node.onclick = onClick;
  return node;
}

function row(...items) {
  const node = element('div', 'row');
  node.append(...items);
  return node;
}

async function copyReference(text) {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    // LAN HTTP pages may lack the async clipboard API. Copy only this selection.
    const previous = document.activeElement;
    const field = element('textarea', 'clipboard-reference');
    field.value = text;
    field.readOnly = true;
    document.body.append(field);
    field.select();
    try { return document.execCommand('copy'); }
    catch { return false; }
    finally {
      field.remove();
      if (previous?.isConnected) previous.focus({preventScroll: true});
    }
  }
}

function confirmAction(title, description, accept, destructive = true) {
  return actionDialog({title, description, accept, destructive});
}

function requestText(title, description, label, value, validate) {
  return actionDialog({title, description, accept: '确定', label, value, validate});
}

function actionDialog({title, description, accept, destructive, label, value, validate, details}) {
  const cancelled = label ? null : false;
  if (dismissActionDialog || $('workspace').hidden) return Promise.resolve(cancelled);
  dismissObjectMenu?.();
  const previous = document.activeElement;
  const dialog = element('dialog', 'action-dialog');
  const heading = element('h2', '', title);
  heading.id = 'action-title';
  const detail = element('p', '', description);
  detail.id = 'action-description';
  dialog.setAttribute('aria-labelledby', heading.id);
  dialog.setAttribute('aria-describedby', detail.id);
  const form = element('form');
  const input = label && element('input');
  const error = element('small', 'danger');
  return new Promise(resolve => {
    function finish(result) {
      if (dismissActionDialog !== cancel) return;
      dismissActionDialog = undefined;
      dialog.close();
      dialog.remove();
      if (previous?.isConnected && !previous.closest('[inert]')) previous.focus({preventScroll: true});
      resolve(result);
    }
    const cancel = () => finish(cancelled);
    dismissActionDialog = cancel;
    const close = button('×', cancel, 'quiet');
    close.setAttribute('aria-label', '关闭对话框');
    form.append(row(heading, close), detail);
    if (details) form.append(details);
    if (input) {
      const field = element('label', '', label);
      input.value = value;
      input.autocomplete = 'off';
      input.spellcheck = false;
      error.id = 'action-error';
      error.setAttribute('role', 'alert');
      input.setAttribute('aria-describedby', error.id);
      input.oninput = () => {
        error.textContent = '';
        input.removeAttribute('aria-invalid');
      };
      field.append(input, error);
      form.append(field);
    }
    const back = button('取消', cancel);
    const submit = element('button', destructive ? 'destructive' : 'primary', accept);
    submit.type = 'submit';
    form.append(row(back, submit));
    form.onsubmit = event => {
      event.preventDefault();
      if (input) {
        const issue = validate?.(input.value);
        if (issue) {
          error.textContent = issue;
          input.setAttribute('aria-invalid', 'true');
          input.focus();
          return;
        }
      }
      finish(input ? input.value : true);
    };
    dialog.oncancel = event => { event.preventDefault(); cancel(); };
    dialog.onclose = cancel;
    (input || back).autofocus = true;
    dialog.append(form);
    document.body.append(dialog);
    dialog.showModal();
    if (input) input.select();
  });
}

// The visible button, keyboard and pointer paths all use the same action list.
// Only the open menu holds document listeners. Rebuilding the host releases it.
function objectMenu(host, title, actions, {localOnly = false} = {}) {
  const more = button('•••', () => open(more), 'quiet object-more');
  more.setAttribute('aria-label', title + '，更多操作');
  more.title = '更多操作 (Shift+F10)';
  more.setAttribute('aria-haspopup', 'menu');
  more.setAttribute('aria-expanded', 'false');
  more.hidden = readOnlyMode && !localOnly;
  function available() {
    return (!readOnlyMode || localOnly) && host.isConnected && !host.closest('[inert]') && !$('workspace').hidden;
  }
  function open(anchor, pointer) {
    if (!available() || more.getAttribute('aria-expanded') === 'true') return dismissObjectMenu?.();
    dismissObjectMenu?.(false);
    const controller = new AbortController();
    const options = {capture: true, signal: controller.signal};
    const menu = element('div', 'object-menu');
    menu.setAttribute('role', 'menu');
    menu.setAttribute('aria-label', title);
    const removal = new MutationObserver(() => {
      if (!host.isConnected || !more.isConnected) close(false);
    });
    const close = (restore = true) => {
      removal.disconnect();
      controller.abort();
      menu.remove();
      more.setAttribute('aria-expanded', 'false');
      dismissObjectMenu = undefined;
      if (restore && available()) anchor.focus({preventScroll: true});
    };
    for (const item of actions()) {
      const entry = button(item.label, () => {
        close();
        if (available()) item.run();
      }, item.danger ? 'danger' : '');
      entry.setAttribute('role', 'menuitem');
      entry.disabled = Boolean(item.disabled);
      entry.tabIndex = -1;
      menu.append(entry);
    }
    const entries = [...menu.children].filter(item => !item.disabled);
    if (!entries.length) return;
    dismissObjectMenu = close;
    more.setAttribute('aria-expanded', 'true');
    const overlay = document.fullscreenElement?.contains(host) ? document.fullscreenElement : document.body;
    overlay.append(menu);
    removal.observe($('workspace'), {childList: true, subtree: true});
    const rect = anchor.getBoundingClientRect();
    const x = pointer ? pointer.clientX : rect.right - menu.offsetWidth;
    const y = pointer ? pointer.clientY : rect.bottom + 4;
    menu.style.left = Math.max(8, Math.min(x, innerWidth - menu.offsetWidth - 8)) + 'px';
    menu.style.top = Math.max(8, Math.min(y, innerHeight - menu.offsetHeight - 8)) + 'px';
    entries[0].focus({preventScroll: true});
    menu.onkeydown = event => {
      const index = entries.indexOf(document.activeElement);
      const next = {ArrowDown: index + 1, ArrowUp: index - 1, Home: 0, End: entries.length - 1}[event.key];
      if (event.key === 'Tab') return close();
      if (event.key !== 'Escape' && !Number.isInteger(next)) return;
      event.preventDefault();
      event.stopPropagation();
      if (event.key === 'Escape') close();
      else entries[(next + entries.length) % entries.length].focus();
    };
    document.addEventListener('pointerdown', event => {
      if (!menu.contains(event.target) && !more.contains(event.target)) close(false);
    }, options);
    document.addEventListener('scroll', event => {
      if (menu.contains(event.target)) return;
      // A scroll that revealed the trigger can be delivered after opening.
      // Dismiss a floating menu only once its anchor actually moves.
      const current = anchor.getBoundingClientRect();
      if (current.top !== rect.top || current.left !== rect.left) close(false);
    }, options);
    window.addEventListener('resize', () => close(false), options);
    document.addEventListener('fullscreenchange', () => close(false), options);
  }
  function request(event) {
    if (event.defaultPrevented || !available() || event.target.closest('input, textarea, select, label, a, [contenteditable=true]')) return;
    event.preventDefault();
    const anchor = event.target.closest('button') || more;
    open(anchor, event.type === 'contextmenu' && event.button === 2 ? event : null);
  }
  host.addEventListener('contextmenu', request);
  host.addEventListener('keydown', event => {
    if (event.key === 'ContextMenu' || (event.shiftKey && event.key === 'F10')) request(event);
  });
  return more;
}
