// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Passwords and peer tokens stay in native dialogs. The app writes MCP
// keys directly to the client's settings.
'use strict';

(() => {
  const t = desktopText.t;
  const login = element('launch-at-login');
  const minimized = element('start-minimized');
  const schedules = element('schedules');
  let paused;
  const port = element('port');
  const coordinator = element('coordinator');
  const openLinks = element('open-links');
  const client = element('mcp-client');
  let savedPort = '';
  // The profile that Switch Profile switches to.
  let switchTarget;
  // The buttons that show the profile's files, named after the file
  // manager of the OS.
  const reveals = document.querySelectorAll('[data-reveal]');
  const showIn = /mac/i.test(navigator.platform)
    ? 'settings.showInFinder'
    : /win/i.test(navigator.platform)
      ? 'settings.showInExplorer'
      : 'settings.showInFiles';
  for (const button of reveals) {
    button.dataset.i18nTitle = showIn;
    button.title = t(showIn);
  }

  const edited = () =>
    port.value !== savedPort &&
    (!savedPort || port.valueAsNumber !== Number(savedPort));

  function updateSave() {
    const hint = element('port-hint');
    hint.hidden = !edited();
    hint.classList.toggle('invalid', !port.validity.valid);
    hint.textContent = t(port.validity.valid ? 'settings.portEdit' : 'settings.portInvalid');
    element('save-port').disabled = !port.validity.valid || !edited();
  }

  function render(view) {
    const profile = view.profile;
    element('profile-section').hidden = !profile;
    if (profile) {
      const separate = profile.separate;
      element('profile-name').textContent = t(
        separate ? 'settings.separateProfile' : 'settings.shellProfile',
      );
      element('profile-hint').textContent = t(
        separate ? 'settings.separateProfileHint' : 'settings.shellProfileHint',
      );
      element('switch-profile').textContent = t(
        separate ? 'settings.useShellProfile' : 'settings.useSeparateProfile',
      );
      switchTarget = separate ? 'shell' : 'separate';
      showValue('config-file', profile.configFile, '');
      showValue('dags-dir', profile.dagsDir, '');
      showValue('data-dir', profile.dataDir, '');
      for (const button of reveals) button.hidden = !profile[button.dataset.reveal];
    }

    login.checked = view.startup.launchAtLogin;
    minimized.checked = view.startup.startMinimized;
    minimized.disabled = !login.checked || !view.trayAvailable;
    element('minimized-hint').textContent = t(
      view.trayAvailable ? 'settings.startMinimizedHint' : 'settings.noTray',
    );
    paused = view.schedulesPaused;
    schedules.disabled = paused == null;
    schedules.textContent = t(paused ? 'tray.resumeSchedules' : 'tray.pauseSchedules');
    element('schedule-hint').textContent = t(
      paused == null
        ? 'settings.schedulesUnknown'
        : paused
          ? 'settings.schedulesPausedHint'
          : 'settings.schedulesRunningHint',
    );

    // Preserve an unfinished edit across window switches and other saves.
    if (!edited()) port.value = view.port ?? '';
    savedPort = String(view.port ?? '');
    updateSave();

    const availability = element('availability');
    availability.hidden = false;
    availability.classList.toggle('online', Boolean(view.url));
    availability.textContent = t(view.url ? 'settings.browserAvailable' : 'settings.browserUnavailable');
    showValue('url', view.url, t('settings.checkMenu'));
    openLinks.checked = view.openLinksWithoutAsking;
    coordinator.checked = view.coordinator;
    element('worker-details').hidden =
      !view.coordinator && !view.coordinatorAddress && !view.caFile;
    showValue('coordinator-address', view.coordinatorAddress, t('settings.notRunning'));
    showValue('ca-file', view.caFile, t('settings.notCreated'));

    const user = view.username ?? t('settings.desktopUser');
    element('sign-in').textContent = t(
      view.browserPassword ? 'settings.signInAs' : 'settings.existingPassword',
      { user },
    );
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
    }
    element('client-count').textContent = t('settings.detected', { count: clients.length });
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
      t('settings.savingStartup'),
      t('settings.savedStartup'),
    );
  });
  element('notified').addEventListener('click', (event) => {
    const button = event.target.closest('[data-unmute]');
    if (!button) return;
    const { unmute: kind, namespace, name } = button.dataset;
    const source = kind === 'workflow' ? { kind, namespace, name } : { kind, name };
    run(
      'set_muted',
      { source, muted: false },
      t('settings.savingNotifications'),
      t('settings.saved'),
    );
  });
  element('notified').addEventListener('change', (event) => {
    const status = event.target.dataset.status;
    if (!status) return;
    run(
      'set_notified',
      { key: status, on: event.target.checked },
      t('settings.savingNotifications'),
      t('settings.saved'),
    );
  });
  schedules.addEventListener('click', () => {
    if (paused == null) return;
    run(
      'set_schedules_paused',
      { paused: !paused },
      t(paused ? 'settings.resumingSchedules' : 'settings.pausingSchedules'),
      t(paused ? 'settings.schedulesResumed' : 'settings.schedulesPaused'),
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
      t('settings.savingPort'),
      t('settings.portSaved'),
    );
  });
  coordinator.addEventListener('change', () =>
    run(
      'save_coordinator',
      { enabled: coordinator.checked },
      t('settings.savingCoordinator'),
      t('settings.coordinatorSaved'),
    ),
  );
  openLinks.addEventListener('change', () =>
    run(
      'save_open_links_without_asking',
      { enabled: openLinks.checked },
      t('settings.savingLinks'),
      t('settings.saved'),
    ),
  );
  for (const button of reveals) {
    button.addEventListener('click', () =>
      run('show_profile_path', { path: button.dataset.reveal }, t('panel.opening')),
    );
  }
  element('switch-profile').addEventListener('click', () =>
    run(
      'switch_profile',
      { target: switchTarget },
      t('settings.switchingProfile'),
    ),
  );
  element('mcp-form').addEventListener('submit', (event) => {
    event.preventDefault();
    run(
      'set_up_mcp_client',
      { client: client.value, role: element('mcp-role').value },
      t('settings.settingUpMcp'),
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
