// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { I18nTemplate } from '@/i18n/I18nTemplate';
import { useI18n } from '@/i18n/I18nProvider';
import { shellQuote } from '@/lib/shellQuote';
import type { TerminalBlock } from './access';
import { CopyableBlock } from './CopyableBlock';

/**
 * The command that opens a shell in the sandbox name of namespace, and
 * makes it from image if there is none. namespace is empty while
 * namespaces are off, and image for the default one. Each value stays one
 * word of the command, whatever it holds.
 */
export function shellCommand(
  name: string,
  namespace: string,
  image = ''
): string {
  const words = ['dagu', 'sandbox', 'shell'];
  if (namespace) words.push('--namespace', namespace);
  if (image) words.push('--image', image);
  words.push(name);
  return words.map(shellQuote).join(' ');
}

/**
 * The command that signs the agent CLI cli in for namespace, a name or an
 * ID, on its host. namespace is empty while namespaces are off.
 */
export function signInCommand(cli: string, namespace: string): string {
  const words = ['dagu', 'sandbox', 'sign-in'];
  if (namespace) words.push('--namespace', namespace);
  words.push(cli);
  return words.map(shellQuote).join(' ');
}

/**
 * Says why the web terminal cannot open the shell, and gives the command
 * that opens it on the host of the sandbox instead: that of the node, or
 * host, the name of the host of a worker.
 */
export function ShellCommand({
  block,
  remoteNode,
  command,
  host,
}: {
  block: TerminalBlock;
  remoteNode: string;
  command: string;
  host?: string;
}): React.ReactElement {
  const { ts } = useI18n();
  const node = <code className="text-xs">{remoteNode}</code>;
  const hostName = host && <code className="text-xs">{host}</code>;
  let why: React.ReactNode;
  if (block === 'remote') {
    why = hostName ? (
      <I18nTemplate
        text="The web terminal opens shells on this server, not on {node}. On the host {host}, run:"
        values={{ node, host: hostName }}
      />
    ) : (
      <I18nTemplate
        text="The web terminal opens shells on this server, not on {node}. On the host of {node}, run:"
        values={{ node }}
      />
    );
  } else if (block === 'no-dag-changes') {
    why = hostName ? (
      <I18nTemplate
        text="The web terminal opens no sandbox while this server does not let people write and run DAGs. On the host {host}, run:"
        values={{ host: hostName }}
      />
    ) : (
      ts(
        'The web terminal opens no sandbox while this server does not let people write and run DAGs. On the host of this server, run:'
      )
    );
  } else {
    why = hostName ? (
      <I18nTemplate
        text="The web terminal opens only with built-in authentication, which tells people apart. On the host {host}, run:"
        values={{ host: hostName }}
      />
    ) : (
      ts(
        'The web terminal opens only with built-in authentication, which tells people apart. On the host of this server, run:'
      )
    );
  }
  return (
    <div className="space-y-1.5 text-sm">
      <p className="text-muted-foreground">{why}</p>
      <CopyableBlock text={command} label={ts('Copy the command')} />
    </div>
  );
}
