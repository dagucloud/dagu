// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { CommandBlock } from '@/components/SetupSteps';
import { IdentitySettingsList } from '@/features/identities/IdentitySettingsList';
import { IdentitySetup } from '@/features/identities/IdentitySetup';
import { scopeOf } from '@/features/identities/settings';
import { useI18n } from '@/i18n/I18nProvider';
import React from 'react';
import { stringify } from 'yaml';
import { type Connection, LOCAL_NODE } from './shared';

/**
 * The target of an identity connection, the setup that makes its provider
 * trust this server, and the YAML that gives the identity to steps. The server
 * leaves the sub out while workload identity is off, and then only the target
 * shows.
 */
export function IdentitySettings({
  connection,
}: {
  connection: Connection;
}): React.ReactElement {
  const { ts } = useI18n();
  const identity = connection.identity ?? {};
  const scope = scopeOf(connection.provider, identity);
  return (
    <>
      <section className="card-obsidian space-y-3 p-3 text-sm">
        <h2 className="text-sm font-semibold">{ts('Identity')}</h2>
        <IdentitySettingsList identity={{ ...identity, scope }} />
      </section>
      {connection.subjectPrefix && (
        <>
          <section className="card-obsidian space-y-3 p-3 text-sm">
            <h2 className="text-sm font-semibold">{ts('Trust this server')}</h2>
            <IdentitySetup
              identity={{ connection: connection.name }}
              provider={connection.provider}
              scope={scope}
              workspace={connection.workspace}
              remoteNode={LOCAL_NODE}
            />
          </section>
          <section className="card-obsidian space-y-3 p-3 text-sm">
            <h2 className="text-sm font-semibold">{ts('Use it in a DAG')}</h2>
            <p>
              {ts(
                'Add this to a DAG that the provider trusts, or to one of its steps. The steps then get short-lived credentials.'
              )}
            </p>
            <CommandBlock
              text={stringify(
                { identity: connection.name },
                // Bare, a name such as 0b1 or 0o7 is a number to the server.
                { defaultKeyType: 'PLAIN', defaultStringType: 'QUOTE_DOUBLE' }
              ).trimEnd()}
              label="Copy YAML"
            />
          </section>
        </>
      )}
    </>
  );
}
