// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Passwords and peer tokens stay in native dialogs. The app writes MCP
// keys directly to the client's settings.
'use strict';

(() => {
  const login = element('launch-at-login');
  const minimized = element('start-minimized');
  const schedules = element('schedules');
  let paused;
  const port = element('port');
  const coordinator = element('coordinator');
  const client = element('mcp-client');
  let savedPort = '';

  const edited = () =>
    port.value !== savedPort &&
    (!savedPort || port.valueAsNumber !== Number(savedPort));

  function updateSave() {
    const hint = element('port-hint');
    hint.hidden = !edited();
    hint.classList.toggle('invalid', !port.validity.valid);
    hint.textContent = port.validity.valid
      ? 'Enter to save · Esc to undo'
      : 'Enter a port from 1 to 65535.';
    element('save-port').disabled = !port.validity.valid || !edited();
  }

  function render(view) {
    login.checked = view.startup.launchAtLogin;
    minimized.checked = view.startup.startMinimized;
    minimized.disabled = !login.checked || !view.trayAvailable;
    element('minimized-hint').textContent = view.trayAvailable
      ? 'Keep the window closed at login.'
      : 'A system tray is required to hide the window.';
    paused = view.schedulesPaused;
    schedules.disabled = paused == null;
    schedules.textContent = paused ? 'Resume Schedules' : 'Pause Schedules';
    element('schedule-hint').textContent = paused == null
      ? 'Schedule status unavailable.'
      : paused
        ? 'Paused. You can still start runs manually.'
        : 'Pause to skip scheduled runs. Active runs continue.';

    // Preserve an unfinished edit across window switches and other saves.
    if (!edited()) port.value = view.port ?? '';
    savedPort = String(view.port ?? '');
    updateSave();

    const availability = element('availability');
    availability.hidden = false;
    availability.classList.toggle('online', Boolean(view.url));
    availability.textContent = view.url
      ? 'Browser available'
      : 'Browser unavailable';
    showValue('url', view.url, 'Check the Dagu menu for details.');
    coordinator.checked = view.coordinator;
    element('worker-details').hidden =
      !view.coordinator && !view.coordinatorAddress && !view.caFile;
    showValue('coordinator-address', view.coordinatorAddress, 'Not running');
    showValue('ca-file', view.caFile, 'Not created yet');

    const user = view.username ?? 'the desktop user';
    element('sign-in').textContent = view.browserPassword
      ? `Sign in as ${user}.`
      : `Use the existing password for ${user}. Dagu Desktop does not store it.`;
    element('sign-in-section').hidden = !view.browserPassword && !view.username;
    element('show-browser-password').hidden = !view.browserPassword;
    element('change-browser-password').hidden = !view.browserPassword;
    element('cli-section').hidden = !view.commandLineTool;

    const clients = view.mcpClients ?? [];
    if (
      clients.length !== client.options.length ||
      clients.some(({ id, name }, i) =>
        client.options[i].value !== id || client.options[i].text !== name
      )
    ) {
      const chosen = client.value;
      client.replaceChildren(
        ...clients.map(({ id, name }) => new Option(name, id)),
      );
      if (clients.some(({ id }) => id === chosen)) client.value = chosen;
      element('client-count').textContent = `${clients.length} detected`;
    }
    element('mcp-form').hidden = clients.length === 0;
    element('tools').hidden = !view.commandLineTool && clients.length === 0;
    element('maintenance').hidden = !view.notices && !view.removable;
    element('notices-section').hidden = !view.notices;
    element('remove').hidden = !view.removable;
  }

  const run = desktopPanel('read_settings', render);
  element('startup').addEventListener('change', () => {
    const startup = {
      launchAtLogin: login.checked,
      startMinimized: minimized.checked,
    };
    run(
      'save_startup',
      { startup },
      'Saving startup settings…',
      'Saved. Changes apply at the next startup.',
    );
  });
  element('notified').addEventListener('change', (event) => {
    const status = event.target.dataset.status;
    if (!status) return;
    run(
      'set_notified',
      { key: status, on: event.target.checked },
      'Saving notifications…',
      'Saved.',
    );
  });
  schedules.addEventListener('click', () => {
    if (paused == null) return;
    run(
      'set_schedules_paused',
      { paused: !paused },
      paused ? 'Resuming schedules…' : 'Pausing schedules…',
      paused ? 'Schedules resumed.' : 'Schedules paused.',
    );
  });
  port.addEventListener('input', updateSave);
  port.addEventListener('keydown', (event) => {
    if (event.key === 'Escape') {
      port.value = savedPort;
      updateSave();
      port.select();
    }
  });
  element('port-form').addEventListener('submit', (event) => {
    event.preventDefault();
    if (element('save-port').disabled) return;
    run(
      'save_port',
      { port: port.valueAsNumber },
      'Saving port…',
      'Port saved.',
    );
  });
  coordinator.addEventListener('change', () =>
    run(
      'save_coordinator',
      { enabled: coordinator.checked },
      'Saving coordinator settings…',
      'Coordinator settings saved.',
    ),
  );
  element('mcp-form').addEventListener('submit', (event) => {
    event.preventDefault();
    run(
      'set_up_mcp_client',
      { client: client.value, role: element('mcp-role').value },
      'Setting up MCP client…',
    );
  });

  for (const command of [
    'show_peer_token',
    'show_browser_password',
    'change_browser_password',
    'remove_app',
    'show_notices',
    'show_shortcuts',
  ]) {
    element(command.replaceAll('_', '-')).addEventListener('click', () =>
      run(command, {}, ''),
    );
  }
})();
