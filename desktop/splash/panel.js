// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

'use strict';

const element = (id) => document.getElementById(id);

function showValue(id, value, placeholder) {
  const field = element(id);
  field.textContent = value ?? placeholder;
  field.nextElementSibling.hidden = !value;
}

// Shows whether the OS shows the app's notifications, and what turns them
// on: the OS's question while the user was never asked, else its settings.
// A page with a switch for each status of a run shows which are on.
function showNotifications({ permission, settings, muted }) {
  const hint = element('notifications-hint');
  const button = element('notifications');
  const switches = document.querySelectorAll('[data-status]');
  element('notifications-section').hidden = permission === 'unavailable';
  if (permission === 'notAsked') {
    hint.textContent = 'Get notified when a run ends or waits for your approval.';
    button.textContent = 'Turn On…';
  } else {
    hint.textContent = permission === 'allowed'
      ? `On. Choose ${switches.length ? 'below' : 'in Settings'} which runs you hear of.`
      : `Off. Turn on notifications for Dagu Desktop in ${settings}.`;
    button.textContent = `Open ${settings}…`;
  }
  button.hidden = permission !== 'notAsked' && !settings;
  for (const status of switches) {
    status.checked = !muted.includes(status.dataset.status);
  }
}

// Each panel reads its own view. Commands that restart Dagu can fail after
// saving, so read back the actual state even when the command fails.
function desktopPanel(read, render) {
  const invoke = (command, args) =>
    window.__TAURI_INTERNALS__.invoke(command, args);
  const controls = element('controls');
  const retry = element('retry');
  const status = element('status');
  const close = element('done');
  const progressDelay = 200;
  let revision = 0;
  let busy = false;
  // Set when the app said the view changed while a command ran.
  let changed = false;
  // The status that asks the user to answer the OS's question.
  let question = '';
  let copyNotice;

  function say(message, state = '') {
    clearTimeout(copyNotice);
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
      return;
    }
    // The OS may take a moment to tell, so the page does not wait for it.
    readNotifications(request);
  }

  async function readNotifications(request) {
    try {
      const notifications = await invoke('read_notifications');
      if (request === revision) showNotifications(notifications);
    } catch {
      if (request === revision) element('notifications-section').hidden = true;
    }
  }

  async function run(command, args, pending, done, asks = false) {
    if (busy || controls.disabled) return;
    busy = true;
    revision++;
    const focused = document.activeElement;
    controls.setAttribute('aria-busy', 'true');
    controls.disabled = true;
    if (close) close.disabled = true;
    // A fast save should show only its result.
    const progress = setTimeout(() => say(pending, 'pending'), progressDelay);
    try {
      const result = await invoke(command, args);
      say(done ?? result ?? '', 'success');
      if (asks) question = status.textContent;
    } catch (err) {
      say(String(err), 'error');
    } finally {
      clearTimeout(progress);
      await refresh();
      controls.removeAttribute('aria-busy');
      busy = false;
      if (close) close.disabled = false;
      if (changed) reread();
      if (document.activeElement === document.body) {
        focused.focus({ preventScroll: true });
      }
    }
  }

  element('install-cli').addEventListener('click', () =>
    run('install_cli', {}, 'Installing the command line tool…'),
  );
  element('notifications').addEventListener('click', () =>
    run('set_up_notifications', {}, 'Opening…', undefined, true),
  );
  for (const button of document.querySelectorAll('.copy')) {
    button.addEventListener('click', async () => {
      const field = button.previousElementSibling;
      try {
        await navigator.clipboard.writeText(field.textContent);
      } catch {
        // Some WebViews do not expose the Clipboard API on app URLs.
        const selection = window.getSelection();
        selection.selectAllChildren(field);
        if (!document.execCommand?.('copy')) {
          say('Use the Copy shortcut to copy the selected text.', 'error');
          return;
        }
        selection.removeAllRanges();
      }
      if (!busy) {
        say('Copied to clipboard.', 'success');
        copyNotice = setTimeout(() => say(''), 2000);
      }
    });
  }
  retry.addEventListener('click', refresh);
  // Reads the view again once the user answered the OS's question. Only
  // the question in the status is then out of date: the answer may come
  // from the other panel.
  function reread() {
    changed = false;
    if (question && status.textContent === question) say('');
    question = '';
    refresh();
  }

  // The app tells the panel once the user answers, also while a command
  // runs.
  window.addEventListener('dagu:refresh', () => {
    if (busy) changed = true;
    else reread();
  });
  window.addEventListener('focus', () => {
    if (!busy) refresh();
  });
  refresh();
  return run;
}
