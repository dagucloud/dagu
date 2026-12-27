// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { ChevronRight } from 'lucide-react';
import React, { useState } from 'react';
import { Link } from 'react-router-dom';
import { IdentitySetupErrorCode, type components } from '@/api/v1/schema';
import { Badge } from '@/components/ui/badge';
import {
  useNamespaces,
  useRequestNamespace,
} from '@/contexts/NamespaceContext';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { useI18n } from '@/i18n/I18nProvider';
import { namespaceLink } from '@/lib/namespace';
import { cn } from '@/lib/utils';
import {
  GLOBAL_WORKSPACE,
  LOCAL_NODE,
  PROVIDER_LABELS,
  connectionPath,
} from '@/pages/connections/shared';
import { IdentitySettingsList } from './IdentitySettingsList';
import { IdentitySetup, SetupError } from './IdentitySetup';
import { scopeOf } from './settings';

type DAGDetails = components['schemas']['DAGDetails'];
type DAGIdentity = components['schemas']['DAGIdentity'];

/**
 * The identities that dag names, each with the steps that get it and, once
 * opened, the sub of its tokens and the setup of its provider. Above them it
 * says when the server signs no token because it is not connected. Nothing
 * shows for a DAG that names none. fileName is the DAG's file and workspace that
 * file's workspace, or empty without one. They decide the sub and the
 * connections, also for a DAG defined in another's file.
 */
export function DAGIdentities({
  dag,
  fileName,
  workspace,
}: {
  dag: DAGDetails;
  fileName: string;
  workspace: string;
}): React.ReactElement | null {
  const { ts } = useI18n();
  if (!dag.identities?.length) return null;
  const notConnected =
    dag.identityErrorCode === IdentitySetupErrorCode.not_connected;
  return (
    <section className="space-y-2" aria-label={ts('Identities')}>
      <h3 className="text-sm font-medium text-foreground">
        {ts('Identities')}
      </h3>
      {notConnected && (
        <SetupError code={IdentitySetupErrorCode.not_connected} />
      )}
      <ul className="space-y-2">
        {dag.identities.map((identity) => (
          <IdentityItem
            key={identity.name}
            identity={identity}
            fileName={fileName}
            workspace={workspace || GLOBAL_WORKSPACE}
            notConnectedShown={notConnected}
          />
        ))}
      </ul>
    </section>
  );
}

function IdentityItem({
  identity: { name, connection, provider, identity, ofDag, steps, secrets },
  fileName,
  workspace,
  notConnectedShown,
}: {
  identity: DAGIdentity;
  fileName: string;
  workspace: string;
  notConnectedShown: boolean;
}): React.ReactElement {
  const { ts } = useI18n();
  const remoteNode = useRemoteNode();
  const namespace = useRequestNamespace();
  const { enabled: namespacesEnabled } = useNamespaces();
  const [open, setOpen] = useState(false);
  const owner = namespacesEnabled ? GLOBAL_WORKSPACE : workspace;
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
            <span className="break-all font-medium">
              {provider ? PROVIDER_LABELS[provider] : name}
            </span>
            {connection && <Badge size="sm">{ts('Connection')}</Badge>}
            {ofDag && <Badge size="sm">{ts('DAG default')}</Badge>}
          </span>
          <span className="block break-words text-xs text-muted-foreground">
            {steps.length > 0
              ? ts('Steps: {steps}', { steps: steps.join(', ') })
              : ts('No step uses it.')}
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
            identity={name}
            provider={provider}
            scope={provider && identity && scopeOf(provider, identity)}
            dag={fileName}
            workspace={workspace}
            remoteNode={remoteNode}
            notConnectedShown={notConnectedShown}
          />
        </div>
      )}
    </li>
  );
}
