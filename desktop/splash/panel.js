// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

'use strict';

const element = (id) => document.getElementById(id);
// The namespace of Dagu that each install has, whose name a muted workflow
// goes without.
const defaultNamespace = 'default';

function showValue(id, value, placeholder) {
  const field = element(id);
  field.textContent = value ?? placeholder;
  field.nextElementSibling.hidden = !value;
}

// Shows whether the OS shows the app's notifications, and what turns them
// on: the OS's question while the user was never asked, else its settings.
// A page with a switch for each kind of notice, the statuses of a run and
// updates, shows which are on, and Settings scrolls to them when a notice
// opened it there. The switch of updates shows only where the app checks
// for them.
function showNotifications({
  permission,
  settings,
  muted,
  mutedWorkflows,
  mutedNamespaces,
  updates,
}) {
  const hint = element('notifications-hint');
  const button = element('notifications');
  const switches = document.querySelectorAll('[data-status]');
  element('notifications-section').hidden = permission === 'unavailable';
  const t = desktopText.t;
  if (permission === 'notAsked') {
    hint.textContent = t('notifications.ask');
    button.textContent = t('notifications.turnOn');
  } else {
    hint.textContent = permission === 'allowed'
      ? t(switches.length ? 'notifications.onBelow' : 'notifications.onInSettings')
      : t('notifications.off', { settings });
    button.textContent = t('notifications.openSettings', { settings });
  }
  button.hidden = permission !== 'notAsked' && !settings;
  for (const status of switches) {
    status.checked = !muted.includes(status.dataset.status);
  }
  const updateNotices = element('update-notices');
  if (updateNotices) updateNotices.hidden = !updates;
  showMuted(mutedWorkflows, mutedNamespaces);
  revealNotifications();
}

// Set while Settings scrolls to its notifications once they show, as when a
// notice opened it there.
let revealing = location.hash === '#notifications';
function revealNotifications() {
  const section = element('notifications-section');
  if (!revealing || section.hidden) return;
  revealing = false;
  section.scrollIntoView({ block: 'start' });
}
window.addEventListener('dagu:notifications', () => {
  revealing = true;
  revealNotifications();
});

// Lists the workflows and namespaces whose notifications are muted, each
// with a button that unmutes it, on a page with the list. A workflow of a
// namespace other than the default one names its namespace. A focused button
// stays focused when its row is drawn again; when its row is gone, as after
// an unmute, the focus moves to the row that takes its place, or to the
// heading of an empty list.
function showMuted(workflows, namespaces) {
  const heading = element('muted');
  if (!heading) return;
  const t = desktopText.t;
  const shown = [...heading.parentElement.querySelectorAll('[data-unmute]')];
  const index = shown.indexOf(document.activeElement);
  const focused = shown[index]?.dataset;
  const rows = [
    ...workflows.map(({ namespace, name }) => ({ kind: 'workflow', namespace, name })),
    ...namespaces.map((name) => ({ kind: 'namespace', namespace: '', name })),
  ].map(({ kind, namespace, name }) => {
    const inNamespace = namespace && namespace !== defaultNamespace;
    const title = document.createElement('span');
    title.className = 'muted-name';
    title.textContent = name;
    const hint = document.createElement('span');
    hint.className = 'hint';
    hint.textContent = inNamespace
      ? t('notifications.workflowIn', { namespace })
      : t(`notifications.${kind}`);
    const label = document.createElement('span');
    label.append(title, hint);
    const button = document.createElement('button');
    button.type = 'button';
    button.textContent = t('notify.unmute');
    button.setAttribute(
      'aria-label',
      t('notifications.unmuteName', { name: inNamespace ? `${name} (${namespace})` : name }),
    );
    button.dataset.unmute = kind;
    button.dataset.namespace = namespace;
    button.dataset.name = name;
    const row = document.createElement('div');
    row.className = 'row muted-row';
    row.append(label, button);
    return row;
  });
  for (const row of heading.parentElement.querySelectorAll('.muted-row')) row.remove();
  heading.after(...rows);
  element('muted-hint').textContent = t(
    rows.length ? 'notifications.mutedHint' : 'notifications.mutedNone',
  );
  if (index < 0) return;
  const buttons = rows.map((row) => row.lastChild);
  const again =
    buttons.find(({ dataset }) =>
      dataset.unmute === focused.unmute &&
      dataset.namespace === focused.namespace &&
      dataset.name === focused.name
    ) ??
    buttons[Math.min(index, buttons.length - 1)] ??
    heading.querySelector('h3');
  again.focus({ preventScroll: true });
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
    await desktopText.ready;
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
    run('install_cli', {}, desktopText.t('panel.installingCli')),
  );
  element('notifications').addEventListener('click', () =>
    run('set_up_notifications', {}, desktopText.t('panel.opening'), undefined, true),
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
          say(desktopText.t('panel.copyShortcut'), 'error');
          return;
        }
        selection.removeAllRanges();
      }
      if (!busy) {
        say(desktopText.t('panel.copied'), 'success');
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
  // The texts of the view follow a change of language, also one that a
  // command of the panel made.
  desktopText.onChange(() => {
    if (busy) changed = true;
    else refresh();
  });
  // The language of the app and of its window, which the panels offer
  // first since a new install starts in the language of the OS.
  const language = element('language');
  const showLanguage = () => {
    language.value = desktopText.locale();
  };
  desktopText.ready.then(showLanguage);
  desktopText.onChange(showLanguage);
  language.addEventListener('change', () =>
    run('set_locale', { locale: language.value }, '', ''),
  );
  refresh();
  return run;
}
