// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// The Settings page. It may call only the commands that
// capabilities/settings.json grants, and receives no credential: the app
// shows the peer token and the browser password in native dialogs, and
// writes an MCP client's API key to the client's settings.
'use strict';

(() => {
  const invoke = (command, args) =>
    window.__TAURI_INTERNALS__.invoke(command, args);
  const element = (id) => document.getElementById(id);
  const say = (text) => {
    element('status').textContent = text;
  };

  // Whether the port field holds an edit that is not saved yet.
  let portEdited = false;

  async function load() {
    const view = await invoke('read_settings');
    if (!portEdited) {
      element('port').value = view.port ?? '';
    }
    element('url').textContent = view.url
      ? `Browsers open Dagu at ${view.url}.`
      : 'Browsers cannot reach Dagu now.';
    element('coordinator').checked = view.coordinator;
    element('coordinator-address').textContent =
      view.coordinatorAddress ?? 'Not running';
    element('ca-file').textContent = view.caFile ?? 'Not created yet';
    // Only a desktop user that the app created has a browser password; the
    // app never changes the password of an account that the user brought.
    const user = view.username ?? 'the desktop user';
    element('sign-in').textContent = view.browserPassword
      ? `Browsers sign in as ${user} with the browser password.`
      : `Browsers sign in as ${user} with the password of that user. ` +
        'Dagu Desktop does not keep or change it.';
    element('sign-in-section').hidden = !view.browserPassword && !view.username;
    element('show-browser-password').hidden = !view.browserPassword;
    element('change-browser-password').hidden = !view.browserPassword;
    element('cli-section').hidden = !view.commandLineTool;
    const clients = view.mcpClients ?? [];
    const client = element('mcp-client');
    const chosen = client.value;
    client.replaceChildren(
      ...clients.map(({ id, name }) => {
        const option = document.createElement('option');
        option.value = id;
        option.textContent = name;
        return option;
      }),
    );
    if (clients.some(({ id }) => id === chosen)) {
      client.value = chosen;
    }
    element('mcp-section').hidden = clients.length === 0;
    element('notices-section').hidden = !view.notices;
    element('remove').hidden = !view.removable;
    element('remove-app').textContent = view.removeLabel;
  }

  // Runs command, then says done and shows the settings again, or says
  // why it failed. A save that restarts Dagu returns once Dagu runs again.
  async function run(command, args, done = '') {
    say(done ? 'Saving…' : '');
    try {
      await invoke(command, args);
      say(done);
      await load();
    } catch (err) {
      say(String(err));
    }
  }

  element('port').addEventListener('input', () => {
    portEdited = true;
  });
  element('port-form').addEventListener('submit', (event) => {
    event.preventDefault();
    portEdited = false;
    const port = Number(element('port').value);
    run('save_port', { port }, 'Saved.');
  });
  element('coordinator').addEventListener('change', (event) =>
    run(
      'save_coordinator',
      { enabled: event.target.checked },
      'Saved.',
    ),
  );
  // Runs command, which returns what to tell the user, with button off
  // until it returns, so that it runs once at a time.
  async function tell(button, command, args, pending) {
    button.disabled = true;
    say(pending);
    try {
      say(await invoke(command, args));
    } catch (err) {
      say(String(err));
    } finally {
      button.disabled = false;
    }
  }

  element('install-cli').addEventListener('click', (event) =>
    tell(event.target, 'install_cli', {}, 'Installing…'),
  );
  element('mcp-form').addEventListener('submit', (event) => {
    event.preventDefault();
    tell(
      element('set-up-mcp'),
      'set_up_mcp_client',
      { client: element('mcp-client').value, role: element('mcp-role').value },
      'Setting up…',
    );
  });
  // Each button's ID is its command's name, with hyphens.
  for (const command of [
    'show_peer_token',
    'show_browser_password',
    'change_browser_password',
    'remove_app',
    'show_notices',
  ]) {
    element(command.replaceAll('_', '-')).addEventListener('click', () =>
      run(command),
    );
  }

  // Dagu may have changed since the page last read it, as when the tray
  // started it.
  window.addEventListener('focus', () => load().catch(() => {}));
  load().catch((err) => say(String(err)));
})();
