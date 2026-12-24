// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { useConfig } from '@/contexts/ConfigContext';
import { I18nTemplate } from '@/i18n/I18nTemplate';

/**
 * Why the terminal of a sandbox cannot open: the web terminal is off, or the
 * sandbox is on a remote node, while the terminal opens on this server.
 */
export type TerminalBlock = 'off' | 'remote';

/**
 * Returns why the terminal of a sandbox of remoteNode cannot open, or null
 * when it can.
 */
export function useTerminalBlock(remoteNode: string): TerminalBlock | null {
  const { terminalEnabled } = useConfig();
  if (!terminalEnabled) return 'off';
  return remoteNode === 'local' ? null : 'remote';
}

/** Says why the terminal of a sandbox cannot open, and what to do instead. */
export function TerminalUnavailableHint({
  block,
  remoteNode,
}: {
  block: TerminalBlock;
  remoteNode: string;
}): React.ReactElement {
  if (block === 'remote') {
    return (
      <I18nTemplate
        text="The terminal opens on this server, not on {node}. Open the UI of {node} for a terminal in its sandboxes."
        values={{ node: <code className="text-xs">{remoteNode}</code> }}
      />
    );
  }
  return (
    <I18nTemplate
      text="The web terminal is off. Set {setting} on the server to open terminals."
      values={{
        setting: <code className="text-xs">DAGU_TERMINAL_ENABLED=true</code>,
      }}
    />
  );
}
