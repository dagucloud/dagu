// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { InlineLoadError } from '@/components/PageStates';
import { CommandBlock } from '@/components/SetupSteps';
import { Button } from '@/components/ui/button';
import { useCanWrite } from '@/contexts/AuthContext';
import { IdentitySettingsList } from '@/features/identities/IdentitySettingsList';
import { IdentitySetup } from '@/features/identities/IdentitySetup';
import { scopeOf } from '@/features/identities/settings';
import { useClient, useQuery } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { Loader2, Pencil } from 'lucide-react';
import React, { useState } from 'react';
import { stringify } from 'yaml';
import {
  type IdentityDraft,
  draftSettings,
  identityDraftReady,
  needsNewTrust,
} from './identity';
import { IdentityFields } from './IdentitySteps';
import { type Connection, LOCAL_NODE, useConnectionAccess } from './shared';

/**
 * The target of an identity connection, the setup that makes its provider
 * trust this server, and the YAML that gives the identity to steps. The server
 * leaves the sub out when it has no usable server ID, and then only the target
 * shows. A manager who may change DAGs changes the target, since it gets the
 * tokens of the DAGs that use it.
 */
export function IdentitySettings({
  connection,
  onSaved,
}: {
  connection: Connection;
  /** Called with the connection as the server saved it. */
  onSaved: (connection: Connection) => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const { canManage } = useConnectionAccess();
  const canWriteDAGs = useCanWrite();
  const [editing, setEditing] = useState(false);
  const [trustNeeded, setTrustNeeded] = useState(false);
  const identity = connection.identity ?? {};
  const scope = scopeOf(connection.provider, identity);
  return (
    <>
      <section className="card-obsidian space-y-3 p-3 text-sm">
        <div className="flex items-center justify-between gap-2">
          <h2 className="text-sm font-semibold">{ts('Identity')}</h2>
          {canManage && canWriteDAGs && !editing && (
            <Button size="sm" onClick={() => setEditing(true)}>
              <Pencil className="h-3.5 w-3.5" />
              {ts('Edit')}
            </Button>
          )}
        </div>
        {editing ? (
          <IdentityEditor
            connection={connection}
            onSaved={(saved, newTrust) => {
              setEditing(false);
              setTrustNeeded((current) => current || newTrust);
              onSaved(saved);
            }}
            onCancel={() => setEditing(false)}
          />
        ) : (
          <>
            <IdentitySettingsList identity={{ ...identity, scope }} />
            {trustNeeded && (
              <p role="status" className="rounded-md bg-warning/10 p-2">
                {ts('Set up trust for the new settings.')}
              </p>
            )}
          </>
        )}
      </section>
      {connection.subjectPrefix && (
        <>
          <section className="card-obsidian space-y-3 p-3 text-sm">
            <h2 className="text-sm font-semibold">{ts('Trust this server')}</h2>
            <IdentitySetup
              // The DAG that a person picked for one scope is none for another.
              key={scope}
              identity={connection.name}
              provider={connection.provider}
              scope={scope}
              settings={identity}
              remoteNode={LOCAL_NODE}
            />
          </section>
          <section className="card-obsidian space-y-3 p-3 text-sm">
            <h2 className="text-sm font-semibold">{ts('Use it in a DAG')}</h2>
            <p>{ts('Add this to a trusted DAG or one of its steps.')}</p>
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

/** Changes the settings of connection, but not its name or its provider. */
function IdentityEditor({
  connection,
  onSaved,
  onCancel,
}: {
  connection: Connection;
  /** newTrust tells whether the provider must be set up again. */
  onSaved: (connection: Connection, newTrust: boolean) => void;
  onCancel: () => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const client = useClient();
  const {
    data: providers,
    error: loadError,
    mutate: reload,
  } = useQuery('/connection-providers', {
    params: { query: { remoteNode: LOCAL_NODE } },
  });
  const fields =
    providers?.providers.find(
      (provider) => provider.name === connection.provider
    )?.identityFields ?? [];
  const before = connection.identity ?? {};
  const [draft, setDraft] = useState<IdentityDraft>({
    provider: connection.provider,
    settings: { ...before } as Record<string, string>,
  });
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function save() {
    setSaving(true);
    setError(null);
    const failed = ts('Could not change the connection.');
    const after = draftSettings(draft);
    try {
      const { data, error: apiError } = await client.PATCH(
        '/connections/{name}',
        {
          params: {
            path: { name: connection.name },
            query: { remoteNode: LOCAL_NODE },
          },
          // The request replaces all settings, so it holds those that stay.
          body: { identity: after },
        }
      );
      if (apiError || !data) throw new Error(apiError?.message || failed);
      onSaved(data, needsNewTrust(before, after, fields));
    } catch (err) {
      setError(err instanceof Error && err.message ? err.message : failed);
    } finally {
      setSaving(false);
    }
  }

  return (
    <div className="space-y-3">
      {error && (
        <p
          role="alert"
          className="whitespace-normal break-words rounded-md bg-destructive/10 p-2 text-destructive"
        >
          {error}
        </p>
      )}
      {loadError && !providers ? (
        <InlineLoadError error={loadError} onRetry={() => void reload()} />
      ) : (
        <IdentityFields fields={fields} draft={draft} onDraft={setDraft} />
      )}
      <div className="flex gap-2">
        <Button
          size="sm"
          variant="primary"
          disabled={!identityDraftReady(draft, fields) || saving}
          onClick={() => void save()}
        >
          {saving && <Loader2 className="h-4 w-4 animate-spin" />}
          {ts('Save')}
        </Button>
        <Button size="sm" variant="ghost" disabled={saving} onClick={onCancel}>
          {ts('Cancel')}
        </Button>
      </div>
    </div>
  );
}
