// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { ChevronRight } from 'lucide-react';
import React, { useState } from 'react';
import { Link } from 'react-router-dom';
import type { components } from '@/api/v1/schema';
import { Badge } from '@/components/ui/badge';
import {
  useNamespaces,
  useRequestNamespace,
} from '@/contexts/NamespaceContext';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { useI18n } from '@/i18n/I18nProvider';
import { namespaceLink } from '@/lib/namespace';
import { cn } from '@/lib/utils';
import { workspaceNameFromLabels } from '@/lib/workspace';
import {
  GLOBAL_WORKSPACE,
  LOCAL_NODE,
  PROVIDER_LABELS,
  connectionPath,
} from '@/pages/connections/shared';
import { IdentitySettingsList } from './IdentitySettingsList';
import { IdentitySetup } from './IdentitySetup';
import { scopeOf } from './settings';

type DAGDetails = components['schemas']['DAGDetails'];
type DAGIdentity = components['schemas']['DAGIdentity'];

/**
 * The identities that dag names, each with the steps that get it and, once
 * opened, the sub of its tokens and the setup of its provider. Nothing shows
 * for a DAG that names none, as while workload identity is off. fileName is
 * the DAG's file, which decides the sub, also for a DAG defined in another's
 * file.
 */
export function DAGIdentities({
  dag,
  fileName,
}: {
  dag: DAGDetails;
  fileName: string;
}): React.ReactElement | null {
  const { ts } = useI18n();
  if (!dag.identities?.length) return null;
  const workspace =
    workspaceNameFromLabels([...(dag.labels ?? []), ...(dag.tags ?? [])]) ||
    GLOBAL_WORKSPACE;
  return (
    <section className="space-y-2" aria-label={ts('Identities')}>
      <h3 className="text-sm font-medium text-foreground">
        {ts('Identities')}
      </h3>
      <ul className="space-y-2">
        {dag.identities.map((identity) => (
          <IdentityItem
            key={
              identity.connection ??
              JSON.stringify([identity.provider, identity.identity])
            }
            identity={identity}
            fileName={fileName}
            workspace={workspace}
          />
        ))}
      </ul>
    </section>
  );
}

function IdentityItem({
  identity: { connection, provider, identity, ofDag, steps, secrets },
  fileName,
  workspace,
}: {
  identity: DAGIdentity;
  fileName: string;
  workspace: string;
}): React.ReactElement {
  const { ts } = useI18n();
  const remoteNode = useRemoteNode();
  const namespace = useRequestNamespace();
  const { enabled: namespacesEnabled } = useNamespaces();
  const [open, setOpen] = useState(false);
  const owner = namespacesEnabled ? GLOBAL_WORKSPACE : workspace;
  const name = connection ?? (provider ? PROVIDER_LABELS[provider] : '');
  return (
    <li className="min-w-0 rounded-md border border-border text-sm">
      <button
        type="button"
        aria-expanded={open}
        onClick={() => setOpen(!open)}
        className="flex w-full min-w-0 items-start gap-2 p-2 text-left hover:bg-muted"
      >
        <ChevronRight
          className={cn(
            'mt-0.5 h-4 w-4 shrink-0 transition-transform',
            open && 'rotate-90'
          )}
        />
        <span className="min-w-0 flex-1 space-y-0.5">
          <span className="flex flex-wrap items-center gap-1.5">
            <span className="break-all font-medium">{name}</span>
            {connection && <Badge size="sm">{ts('Connection')}</Badge>}
            {ofDag && <Badge size="sm">{ts('DAG default')}</Badge>}
          </span>
          <span className="block break-words text-xs text-muted-foreground">
            {steps.length > 0
              ? ts('Steps: {steps}', { steps: steps.join(', ') })
              : ts('No step gets it.')}
          </span>
          {secrets.length > 0 && (
            <span className="block break-words text-xs text-muted-foreground">
              {ts('Secrets: {secrets}', { secrets: secrets.join(', ') })}
            </span>
          )}
        </span>
      </button>
      {open && (
        <div className="space-y-3 border-t border-border p-2">
          {connection && remoteNode === LOCAL_NODE && (
            <Link
              to={namespaceLink(connectionPath(connection, owner), namespace)}
              className="text-primary hover:underline"
            >
              {ts('Open the connection')}
            </Link>
          )}
          {identity && <IdentitySettingsList identity={identity} />}
          <IdentitySetup
            identity={connection ? { connection } : { provider, identity }}
            provider={provider}
            scope={provider && identity && scopeOf(provider, identity)}
            dag={fileName}
            workspace={workspace}
            remoteNode={remoteNode}
          />
        </div>
      )}
    </li>
  );
}
