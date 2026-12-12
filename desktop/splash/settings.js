// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// Passwords and peer tokens stay in native dialogs. The app writes MCP
// keys directly to the client's settings.
'use strict';

(() => {
  const port = element('port');
  const coordinator = element('coordinator');
  const client = element('mcp-client');
  let savedPort = '';

  const edited = () =>
    port.value !== savedPort && port.valueAsNumber !== Number(savedPort);

  function updateSave() {
    element('save-port').disabled = !port.validity.valid || !edited();
  }

  function render(view) {
    // Preserve an unfinished edit across window switches and other saves.
    if (!edited()) port.value = view.port ?? '';
    savedPort = String(view.port ?? '');
    updateSave();

    element('url').textContent = view.url ?? 'Browser access unavailable';
    coordinator.checked = view.coordinator;
    element('coordinator-address').textContent =
      view.coordinatorAddress ?? 'Not running';
    element('ca-file').textContent = view.caFile ?? 'Not created yet';

    const user = view.username ?? 'the desktop user';
    element('sign-in').textContent = view.browserPassword
      ? `Sign in as ${user}.`
      : `Use the existing password for ${user}. Dagu Desktop does not store it.`;
    element('sign-in-section').hidden = !view.browserPassword && !view.username;
    element('show-browser-password').hidden = !view.browserPassword;
    element('change-browser-password').hidden = !view.browserPassword;
    element('cli-section').hidden = !view.commandLineTool;

    const clients = view.mcpClients ?? [];
    const chosen = client.value;
    client.replaceChildren(
      ...clients.map(({ id, name }) => new Option(name, id)),
    );
    if (clients.some(({ id }) => id === chosen)) client.value = chosen;
    element('mcp-section').hidden = clients.length === 0;
    element('notices-section').hidden = !view.notices;
    element('remove').hidden = !view.removable;
    element('remove-app').textContent = view.removeLabel;
  }

  const run = desktopPanel('read_settings', render);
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
  ]) {
    element(command.replaceAll('_', '-')).addEventListener('click', () =>
      run(command, {}, ''),
    );
  }
})();
