// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// The welcome panel receives shell credential names, never their values.
'use strict';

(() => {
  const list = element('credentials');
  const selected = () =>
    [...list.querySelectorAll('input:checked')].map((box) => box.value);

  function updateKeep() {
    element('keep').disabled = selected().length === 0;
  }

  function render(view) {
    element('data-dir').textContent = view.dataDir ?? 'Not known yet';
    element('url').textContent = view.url ?? 'Shown once Dagu runs';
    const password = view.browserPassword
      ? 'the browser password from Settings'
      : 'your existing password';
    element('sign-in').textContent = view.username
      ? `In a browser, sign in as ${view.username} with ${password}.`
      : '';

    // Keep focus and selections when the window becomes active again.
    const remaining = new Set(view.credentials);
    for (const box of list.querySelectorAll('input')) {
      if (!remaining.delete(box.value)) box.parentElement.remove();
    }
    for (const name of remaining) {
      const label = document.createElement('label');
      label.className = 'check';
      const box = document.createElement('input');
      box.type = 'checkbox';
      box.value = name;
      box.checked = true;
      label.append(box, name);
      list.append(label);
    }
    updateKeep();
    element('credentials-section').hidden = view.credentials.length === 0;
    element('unsupported').textContent = view.unsupported.join(', ');
    element('unsupported-section').hidden = view.unsupported.length === 0;
    element('cli-section').hidden = !view.commandLineTool;
  }

  const run = desktopPanel('read_welcome', render);
  list.addEventListener('change', updateKeep);
  element('keep').addEventListener('click', () =>
    run(
      'keep_credentials',
      { names: selected() },
      'Saving to Keychain…',
      'Saved. Dagu is restarting.',
    ),
  );
})();
