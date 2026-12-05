// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// The welcome panel. It may call only the commands that
// capabilities/welcome.json grants, and receives the names of the shell
// credentials, never their values.
'use strict';

(() => {
  const invoke = (command, args) =>
    window.__TAURI_INTERNALS__.invoke(command, args);
  const element = (id) => document.getElementById(id);
  const say = (text) => {
    element('status').textContent = text;
  };

  // The credentials that the user unchecked, which stay unchecked when the
  // page shows the settings again.
  const unchecked = new Set();

  async function load() {
    const view = await invoke('read_welcome');
    element('data-dir').textContent = view.dataDir ?? 'Not known yet';
    element('url').textContent = view.url ?? 'Shown once Dagu runs';
    const password = view.browserPassword
      ? 'the browser password, which Settings shows'
      : 'the password of that user';
    element('sign-in').textContent = view.username
      ? `Browsers sign in as ${view.username} with ${password}.`
      : '';
    const list = element('credentials');
    list.replaceChildren(
      ...view.credentials.map((name) => {
        const label = document.createElement('label');
        label.className = 'check';
        const box = document.createElement('input');
        box.type = 'checkbox';
        box.value = name;
        box.checked = !unchecked.has(name);
        box.addEventListener('change', () => {
          if (box.checked) {
            unchecked.delete(name);
          } else {
            unchecked.add(name);
          }
        });
        label.append(box, name);
        return label;
      }),
    );
    element('credentials-section').hidden = view.credentials.length === 0;
    element('unsupported').textContent = view.unsupported.join(', ');
    element('unsupported-section').hidden = view.unsupported.length === 0;
    element('cli-section').hidden = !view.commandLineTool;
  }

  element('install-cli').addEventListener('click', async (event) => {
    // One install at a time, so that the PATH question comes once.
    event.target.disabled = true;
    say('Installing…');
    try {
      say(await invoke('install_cli'));
    } catch (err) {
      say(String(err));
    } finally {
      event.target.disabled = false;
    }
  });

  element('keep').addEventListener('click', async () => {
    const names = [
      ...element('credentials').querySelectorAll('input:checked'),
    ].map((box) => box.value);
    say('Keeping…');
    try {
      await invoke('keep_credentials', { names });
      say('Kept. Dagu restarts to use them.');
      await load();
    } catch (err) {
      say(String(err));
    }
  });

  // Dagu may have started since the page last read it.
  window.addEventListener('focus', () => load().catch(() => {}));
  load().catch((err) => say(String(err)));
})();
