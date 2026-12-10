// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { Button } from '@/components/ui/button';
import { DAGNameInputModal } from '@/components/DAGNameInputModal';
import { useClient, useQuery } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { ensureWorkspaceLabelInDAGSpec } from '@/lib/dagSpec';
import { FilePlus2 } from 'lucide-react';
import React, { useState } from 'react';
import { useNavigate } from 'react-router-dom';
import {
  type Connection,
  GLOBAL_WORKSPACE,
  LOCAL_NODE,
  useConnectionAccess,
} from './shared';

/**
 * The starter DAGs that name a connection, each created as a DAG of the
 * connection's workspace, whose editor then opens. Shown to users who may
 * write DAGs there.
 */
export function StarterDAGs({
  connection,
}: {
  connection: Connection;
}): React.ReactElement | null {
  const { ts } = useI18n();
  const client = useClient();
  const navigate = useNavigate();
  const { canTest: canWrite } = useConnectionAccess(connection.workspace);
  const { data } = useQuery(
    '/connection-templates',
    canWrite
      ? {
          params: {
            query: { connection: connection.name, remoteNode: LOCAL_NODE },
          },
        }
      : null,
    { revalidateOnFocus: false }
  );
  const [spec, setSpec] = useState<string | null>(null);
  const [creating, setCreating] = useState(false);
  const [error, setError] = useState<string | null>(null);

  if (!canWrite || !data?.templates.length) return null;

  function close() {
    setSpec(null);
    setError(null);
  }

  async function create(name: string) {
    if (spec === null) return;
    setCreating(true);
    setError(null);
    try {
      const { error: apiError } = await client.POST('/dags', {
        params: { query: { remoteNode: LOCAL_NODE } },
        body: {
          name,
          spec:
            connection.workspace === GLOBAL_WORKSPACE
              ? spec
              : ensureWorkspaceLabelInDAGSpec(spec, connection.workspace),
        },
      });
      if (apiError) {
        setError(apiError.message || ts('Could not create the DAG.'));
        return;
      }
    } catch {
      // Not retried: the server may have created the DAG.
      setError(ts('Could not create the DAG.'));
      return;
    } finally {
      setCreating(false);
    }
    navigate(`/dags/${encodeURIComponent(name)}/spec`);
  }

  return (
    <div className="space-y-2">
      <p className="font-medium">{ts('Start from a template')}</p>
      <ul className="space-y-2">
        {data.templates.map((template) => (
          <li
            key={template.id}
            className="flex items-center justify-between gap-3 rounded-md border border-border p-2"
          >
            <div className="min-w-0">
              <p className="font-mono text-xs">{template.id}</p>
              <p className="text-muted-foreground">{template.description}</p>
            </div>
            <Button
              variant="outline"
              size="sm"
              onClick={() => setSpec(template.spec)}
            >
              <FilePlus2 className="h-4 w-4" />
              {ts('Create DAG')}
            </Button>
          </li>
        ))}
      </ul>
      <DAGNameInputModal
        isOpen={spec !== null}
        onClose={close}
        onSubmit={(name) => void create(name)}
        mode="create"
        isLoading={creating}
        externalError={error}
      />
    </div>
  );
}
