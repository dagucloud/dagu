// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

'use strict';

const element = (id) => document.getElementById(id);

// Each panel reads its own view. Commands that restart Dagu can fail after
// saving, so read back the actual state even when the command fails.
function desktopPanel(read, render) {
  const invoke = (command, args) =>
    window.__TAURI_INTERNALS__.invoke(command, args);
  const controls = element('controls');
  const retry = element('retry');
  const status = element('status');
  let revision = 0;
  let busy = false;

  function say(message, state = '') {
    status.textContent = message;
    status.dataset.state = state;
  }

  async function refresh() {
    const request = ++revision;
    try {
      const view = await invoke(read);
      if (request !== revision) return;
      render(view);
      if (!retry.hidden) say('');
      retry.hidden = true;
      controls.disabled = false;
    } catch (err) {
      if (request !== revision) return;
      controls.disabled = true;
      retry.hidden = false;
      say(String(err), 'error');
    }
  }

  async function run(command, args, pending, done) {
    if (busy || controls.disabled) return;
    busy = true;
    revision++;
    const focused = document.activeElement;
    controls.disabled = true;
    say(pending, 'pending');
    try {
      const result = await invoke(command, args);
      say(done ?? result ?? '', 'success');
    } catch (err) {
      say(String(err), 'error');
    } finally {
      await refresh();
      busy = false;
      if (document.activeElement === document.body)
        focused.focus({ preventScroll: true });
    }
  }

  element('install-cli').addEventListener('click', () =>
    run('install_cli', {}, 'Installing the command line tool…'),
  );
  retry.addEventListener('click', refresh);
  window.addEventListener('focus', () => {
    if (!busy) refresh();
  });
  refresh();
  return run;
}
