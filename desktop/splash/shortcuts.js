// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

'use strict';

(() => {
  const t = desktopText.t;
  const { defaults, mac, chord, display } = desktopKeys;
  const label = (id) => t(`keys.${id}`);
  const invoke = (name, args) => window.__TAURI_INTERNALS__.invoke(name, args);
  const status = document.getElementById('status');
  const reset = document.getElementById('reset');
  const done = document.getElementById('done');
  const list = document.getElementById('bindings');
  const buttons = new Map();
  let bindings = {};
  let recording;
  let saving = false;

  function render(message = '', state = '') {
    status.textContent = message;
    status.dataset.state = state;
    reset.disabled = saving || !Object.keys(bindings).length;
    done.disabled = saving;
    for (const [id, button] of buttons) {
      button.disabled = saving;
      button.setAttribute('aria-pressed', String(recording === id));
      button.lastElementChild.textContent = recording === id
        ? t('shortcuts.pressKeys') : display(bindings[id] || defaults[id]);
    }
  }

  function cancel() {
    if (!recording) return;
    recording = undefined;
    render();
  }

  async function save(next) {
    const focus = document.activeElement;
    recording = undefined;
    saving = true;
    render(t('shortcuts.saving'), 'pending');
    let error;
    try {
      await invoke('save_shortcuts', { bindings: next });
      bindings = next;
    } catch (err) {
      error = String(err);
    } finally {
      saving = false;
      render(error || t('shortcuts.saved'), error ? 'error' : 'success');
      if (focus.disabled) done.focus();
      else focus.focus();
    }
  }

  function record(event) {
    if (event.key === 'Escape') {
      if (recording) cancel();
      else done.click();
      return;
    }
    if (!recording || event.key === 'Tab') return;
    event.preventDefault();
    if (event.repeat || ['Meta', 'Control', 'Shift', 'Alt'].includes(event.key)) return;
    const key = chord(event);
    const mod = mac ? 'Meta' : 'Control';
    if (!key?.startsWith(mod + '+') && !/^Alt\+Arrow(Left|Right)$/.test(key)) {
      render(t('shortcuts.include', { key: mac ? '⌘' : 'Ctrl' }), 'error');
      return;
    }
    if (/^(Meta|Control)\+([ACHMQSVWXZ.]|Shift\+[QZ])$/.test(key)) {
      render(t('shortcuts.reserved', { key: display(key) }), 'error');
      return;
    }
    const conflict = desktopKeys.actionFor(key, bindings);
    if (conflict && conflict !== recording) {
      render(t('shortcuts.usedBy', { action: label(conflict) }), 'error');
      return;
    }
    const next = { ...bindings, [recording]: key };
    if (key === (bindings[recording] || defaults[recording])) {
      cancel();
      return;
    }
    if (key === defaults[recording]) delete next[recording];
    save(next);
  }

  document.getElementById('mac').hidden = !mac;
  done.addEventListener('click', () => invoke('plugin:window|close'));
  reset.addEventListener('click', () => save({}));
  window.addEventListener('keydown', record);
  window.addEventListener('blur', cancel);
  desktopText.onChange(() => render());
  desktopText.ready.then(() => invoke('read_shortcuts')).then(saved => {
    bindings = saved;
    for (const id of Object.keys(defaults)) {
      const button = document.createElement('button');
      button.type = 'button';
      button.className = 'row';
      const name = document.createElement('span');
      name.dataset.i18n = `keys.${id}`;
      name.textContent = label(id);
      button.append(name, document.createElement('kbd'));
      button.addEventListener('click', () => {
        button.focus();
        recording = recording === id ? undefined : id;
        render(recording ? t('shortcuts.hold', { key: mac ? '⌘' : 'Ctrl' }) : '');
      });
      button.addEventListener('blur', cancel);
      list.append(button);
      buttons.set(id, button);
    }
    render();
  }).catch(err => render(String(err), 'error'));
})();
