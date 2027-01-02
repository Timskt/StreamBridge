'use strict';

function liveClamp(value, min = 0, max = 1) {
  return Math.max(min, Math.min(max, value));
}

function liveStickVector(x, y, deadZone, reverseX, reverseY) {
  const radius = Math.hypot(x, y);
  if (radius <= deadZone) return {x: 0, y: 0};
  const factor = (Math.min(radius, 1) - deadZone) / (radius * (1 - deadZone));
  return {x: x * factor * (reverseX ? -1 : 1), y: y * factor * (reverseY ? -1 : 1)};
}

function liveGestureControls({signal, root, viewport, stick, hat, map, camera, full, shot, applyPreset, stop, brake, motion, settings, position, selectRegion}) {
  const listen = (host, event, listener, options) => host.addEventListener(event, listener, {...options, signal});
  const pointers = new Map();
  const held = new Set();
  let figure, pinch, mapPointer, stickPointer;
  let joystickX = 0, joystickY = 0;
  let tick = 0, lastTick = 0;
  let gamepad = null;

  function clearStick() {
    stickPointer = undefined;
    joystickX = joystickY = 0;
    hat.style.transform = '';
  }

  function halt() {
    held.clear();
    pointers.clear();
    if (figure) selectRegion(null, false);
    figure = pinch = mapPointer = undefined;
    clearStick();
    if (gamepad !== null) {
      gamepad = null;
      settings.onGamepadEnd?.();
    }
    lastTick = 0;
    cancelAnimationFrame(tick);
    tick = 0;
    stop();
  }

  function keyVector(first, second) {
    return Number(second.some(key => held.has(key))) - Number(first.some(key => held.has(key)));
  }

  function gamepadAxis() {
    if (gamepad === null) return {x: 0, y: 0, zoom: 0};
    const pad = navigator.getGamepads?.()[gamepad];
    if (!pad?.connected || document.hidden || !root.contains(document.activeElement)) {
      gamepad = null;
      settings.onGamepadEnd?.();
      return {x: 0, y: 0, zoom: 0};
    }
    return {x: pad.axes[0] || 0, y: pad.axes[1] || 0, zoom: -(pad.axes[3] || 0)};
  }

  function step(now) {
    tick = 0;
    const elapsed = lastTick ? Math.min(48, now - lastTick) : 16;
    lastTick = now;
    const pad = gamepadAxis();
    const {x, y} = liveStickVector(
      joystickX || keyVector(['a','arrowleft'], ['d','arrowright']) || pad.x,
      joystickY || keyVector(['w','arrowup'], ['s','arrowdown']) || pad.y,
      stickPointer !== undefined || gamepad !== null ? settings.deadZone() : 0, settings.reverseX(), settings.reverseY());
    const zoom = keyVector(['e'], ['q']) || (Math.abs(pad.zoom) >= settings.deadZone() ? pad.zoom : 0);
    const speed = settings.speed() * (held.has('shift') ? .2 : 1);
    motion(x * speed, y * speed, zoom * speed, elapsed);
    if (stickPointer !== undefined || held.size > 0 || gamepad !== null) tick = requestAnimationFrame(step);
    else lastTick = 0;
  }

  function startTick() {
    if (!tick) tick = requestAnimationFrame(step);
  }

  function updateStick(event) {
    const bounds = stick.getBoundingClientRect();
    const radius = bounds.width / 2;
    const x = (event.clientX - bounds.left - radius) / radius;
    const y = (event.clientY - bounds.top - radius) / radius;
    const length = Math.max(1, Math.hypot(x, y));
    joystickX = x / length;
    joystickY = y / length;
    const travel = Math.max(0, radius - hat.offsetWidth / 2 - 2);
    hat.style.transform = 'translate(' + Math.round(joystickX * travel) + 'px,' + Math.round(joystickY * travel) + 'px)';
  }

  listen(stick, 'pointerdown', event => {
    if (event.button !== 0 || stickPointer !== undefined || !camera.ready()) return;
    stick.focus({preventScroll: true});
    stickPointer = event.pointerId;
    stick.setPointerCapture(event.pointerId);
    updateStick(event);
    startTick();
  });
  listen(stick, 'pointermove', event => {
    if (stickPointer === event.pointerId) updateStick(event);
  });
  for (const eventName of ['pointerup', 'pointercancel', 'lostpointercapture']) {
    listen(stick, eventName, event => {
      if (event.pointerId !== stickPointer) return;
      clearStick();
      stop();
    });
  }

  function pinchState() {
    const [a, b] = pointers.values();
    return {point: {x: (a.x + b.x) / 2, y: (a.y + b.y) / 2},
      distance: Math.hypot(a.clientX - b.clientX, a.clientY - b.clientY)};
  }

  listen(viewport, 'pointerdown', event => {
    if (event.button !== 0 || !camera.local() || pointers.size >= 2) return;
    const point = position(event);
    if (!point) return;
    const valid = !pointers.size || event.pointerType === 'touch';
    if (!valid) return;
    viewport.focus({preventScroll: true});
    viewport.setPointerCapture(event.pointerId);
    pointers.set(event.pointerId, point);
    if (pointers.size === 2) {
      pinch = {...pinchState(), view: camera.value()};
      figure = undefined;
      selectRegion(null, false);
    } else if (viewport.dataset.mode === 'region') figure = point;
  });

  listen(viewport, 'pointermove', event => {
    const previous = pointers.get(event.pointerId);
    if (!previous || !camera.local()) return;
    const point = position(event, true);
    if (!point) return;
    pointers.set(event.pointerId, point);
    if (pinch) {
      const next = pinchState();
      // Ignore nearly coincident contacts until their separation is measurable in CSS pixels.
      if (pinch.distance < 4) pinch = {...next, view: camera.value()};
      else camera.zoom(pinch.view.zoom * next.distance / pinch.distance, next.point, pinch);
    } else if (figure) selectRegion({start: figure, end: point}, false);
    else camera.pan(previous.x - point.x, previous.y - point.y);
  });

  for (const name of ['pointerup', 'pointercancel', 'lostpointercapture']) {
    listen(viewport, name, event => {
      const previous = pointers.get(event.pointerId);
      if (!previous) return;
      pointers.delete(event.pointerId);
      pinch = undefined;
      if (figure) selectRegion(name === 'pointerup' ? {start: figure, end: position(event, true) || previous} : null, name === 'pointerup');
      figure = undefined;
    });
  }
  listen(viewport, 'wheel', event => {
    if (!camera.local() || event.ctrlKey || event.metaKey) return;
    const point = position(event);
    if (!point) return;
    event.preventDefault();
    const change = .0018 * (event.deltaMode === 1 ? 16 : event.deltaMode === 2 ? 120 : 1);
    camera.zoom(camera.value().zoom * Math.exp(-liveClamp(event.deltaY * change, -.8, .8)), point);
  }, {passive: false});
  listen(viewport, 'dblclick', event => {
    if (!camera.local() || viewport.dataset.mode === 'region') return;
    const point = position(event);
    if (point) camera.center(point);
  });

  function useMap(event) {
    const box = map.getBoundingClientRect();
    const point = {x: liveClamp((event.clientX - box.left) / box.width), y: liveClamp((event.clientY - box.top) / box.height)};
    if (event.shiftKey) camera.zoom(1 / Math.max(.125, Math.abs(point.x - camera.value().x) * 2, Math.abs(point.y - camera.value().y) * 2));
    else camera.centerAt(point);
  }
  listen(map, 'pointerdown', event => {
    if (!camera.local() || event.button !== 0 || mapPointer !== undefined) return;
    mapPointer = event.pointerId;
    map.focus({preventScroll: true});
    map.setPointerCapture(event.pointerId);
    useMap(event);
  });
  listen(map, 'pointermove', event => { if (mapPointer === event.pointerId && camera.local()) useMap(event); });
  for (const name of ['pointerup', 'pointercancel', 'lostpointercapture']) {
    listen(map, name, event => { if (event.pointerId === mapPointer) mapPointer = undefined; });
  }

  const continuous = new Set(['w','a','s','d','arrowup','arrowleft','arrowdown','arrowright','q','e']);
  listen(root, 'keydown', event => {
    if (event.target.closest('input, select, textarea, [contenteditable=true], dialog') || event.ctrlKey || event.metaKey || event.altKey) return;
    const key = event.key.toLowerCase();
    // Keep the normal activation keys of buttons, even inside the console.
    if (event.target.closest('button, summary') && !['f','p'].includes(key)) return;
    const applicable = continuous.has(key) || key === 'shift' && held.size > 0;
    if (applicable && camera.ready()) {
      if (key !== 'shift') event.preventDefault();
      if (event.shiftKey) held.add('shift');
      held.add(key);
      startTick();
    } else if (!event.repeat && key === ' ' && camera.ready()) {
      event.preventDefault();
      halt();
      brake();
    } else if (!event.repeat && key === 'home' && camera.local()) {
      event.preventDefault();
      camera.reset();
    } else if (!event.repeat && key === 'f') {
      event.preventDefault();
      full();
    } else if (!event.repeat && key === 'p' && camera.local()) {
      event.preventDefault();
      shot();
    } else if (!event.repeat && /^[1-9]$/.test(key) && camera.local() && applyPreset(Number(key) - 1)) {
      event.preventDefault();
    }
  });
  listen(window, 'keyup', event => {
    if (held.delete(event.key.toLowerCase()) && ![...held].some(key => continuous.has(key))) {
      held.clear();
      stop();
    }
  });
  listen(root, 'focusout', event => {
    const next = event.relatedTarget;
    if (!next || !root.contains(next) || next.closest('input, select, textarea, [contenteditable=true]')) halt();
  });
  listen(window, 'blur', halt);
  listen(document, 'visibilitychange', () => { if (document.hidden) halt(); });
  signal.addEventListener('abort', halt, {once: true});

  return {halt, gamepad(enable) {
    if (!enable) {
      halt();
      return false;
    }
    try { gamepad = Array.from(navigator.getGamepads?.() || []).find(pad => pad?.connected)?.index ?? null; }
    catch { gamepad = null; }
    if (gamepad !== null) startTick();
    return gamepad !== null;
  }};
}
