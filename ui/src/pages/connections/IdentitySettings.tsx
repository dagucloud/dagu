// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { IdentitySettingsList } from '@/features/identities/IdentitySettingsList';
import { IdentitySetup } from '@/features/identities/IdentitySetup';
import { scopeOf, subjectForm } from '@/features/identities/settings';
import { useI18n } from '@/i18n/I18nProvider';
import React from 'react';
import { type Connection, CopyableValue, LOCAL_NODE } from './shared';

/**
 * The target of an identity connection, the issuer and the form of the sub
 * that its provider must trust, and the setup that makes it do so. The server
 * leaves the sub out while workload identity is off, and then only the
 * target shows.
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
        {connection.issuer && (
          <CopyableValue label={ts('Issuer (iss)')} value={connection.issuer} />
        )}
        {connection.subjectPrefix && (
          <CopyableValue
            label={ts('Form of the subject (sub)')}
            value={subjectForm(
              scope,
              connection.subjectPrefix,
              ts('path of the DAG’s file')
            )}
          />
        )}
      </section>
      {connection.subjectPrefix && (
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
      )}
    </>
  );
}
