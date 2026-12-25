// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Box } from 'lucide-react';
import { type ReactNode, useState } from 'react';
import { Link } from 'react-router-dom';
import { NodeStatus, SandboxLimit, type components } from '@/api/v1/schema';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { useRequestNamespace } from '@/contexts/NamespaceContext';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { I18nTemplate } from '@/i18n/I18nTemplate';
import { useI18n } from '@/i18n/I18nProvider';
import { isHarnessStep } from '@/lib/harness-step';
import { useHostSupported, useShellAccess } from '@/pages/sandboxes/access';
import { CopyableBlock } from '@/pages/sandboxes/CopyableBlock';
import { hostID, useSandboxHosts } from '@/pages/sandboxes/hosts';
import { sandboxPath } from '@/pages/sandboxes/paths';
import { ShellCommand, shellCommand } from '@/pages/sandboxes/ShellCommand';
import type { ApiNode } from '../contracts';

type NodeSandbox = components['schemas']['NodeSandbox'];

// The refused destinations shown before the user asks for all of them.
const REFUSED_SHOWN = 5;
// The characters of a digest shown after its algorithm.
const DIGEST_SHOWN = 12;
// The worker ID of a run on the node itself, which runs no worker.
const LOCAL_WORKER = 'local';

/**
 * The sandbox of the latest attempt of a step: its name, its image and the
 * digest of that, each limit that it reached, and the destinations that it
 * refused. A `harness.run` step that failed in a named sandbox offers an
 * admin the page of that sandbox, whose terminal signs its CLI in. workerId
 * is the worker of the run, on whose host the sandbox is.
 */
export function StepSandbox({
  node,
  sandbox,
  workerId,
}: {
  node: ApiNode;
  sandbox: NodeSandbox;
  workerId?: string;
}) {
  const { ts } = useI18n();
  const limits = sandbox.limits ?? [];
  const refused = sandbox.refused ?? [];
  return (
    <section
      className="space-y-1 text-xs text-muted-foreground"
      aria-label={ts('Sandbox')}
      data-testid="ww-step-sandbox"
    >
      <div className="font-medium">{ts('Sandbox')}</div>
      <div className="break-words">
        <span className="font-mono text-foreground/80">
          {sandbox.name ?? ts('A sandbox of the run')}
        </span>
        {sandbox.image && (
          <>
            {' · '}
            <span className="font-mono" title={sandbox.digest}>
              {sandbox.image}
              {sandbox.digest && `@${shortDigest(sandbox.digest)}`}
            </span>
          </>
        )}
      </div>
      {limits.length > 0 && (
        <div className="flex flex-wrap items-center gap-1">
          {limits.map((limit) => (
            <Badge key={limit} variant="warning" size="sm">
              {limit === SandboxLimit.memory
                ? ts('Reached its memory limit')
                : ts('Reached its disk limit')}
            </Badge>
          ))}
        </div>
      )}
      {refused.length > 0 && <RefusedList refused={refused} />}
      {sandbox.name &&
        isHarnessStep(node.step) &&
        node.status === NodeStatus.Failed && (
          <SandboxSignIn
            name={sandbox.name}
            image={sandbox.image ?? ''}
            workerId={workerId}
          />
        )}
    </section>
  );
}

function shortDigest(digest: string): string {
  const [algorithm, hex] = digest.split(':', 2);
  return hex && hex.length > DIGEST_SHOWN
    ? `${algorithm}:${hex.slice(0, DIGEST_SHOWN)}…`
    : digest;
}

function RefusedList({ refused }: { refused: string[] }) {
  const { ts } = useI18n();
  const [all, setAll] = useState(false);
  const shown = all ? refused : refused.slice(0, REFUSED_SHOWN);
  return (
    <div>
      <div>
        {ts('Refused destinations ({count})', { count: refused.length })}
      </div>
      <ul className="font-mono text-foreground/80">
        {shown.map((destination) => (
          <li key={destination} className="break-words">
            {destination}
          </li>
        ))}
      </ul>
      {refused.length > REFUSED_SHOWN && (
        <Button
          type="button"
          variant="link"
          size="xs"
          className="h-auto px-0"
          aria-expanded={all}
          onClick={() => setAll(!all)}
        >
          {all
            ? ts('Show less')
            : ts('Show all {count}', { count: refused.length })}
        </Button>
      )}
    </div>
  );
}

/**
 * Links to the page of the sandbox on the node of the run, or on the host
 * of its worker, whose terminal signs the CLI in. A run of a remote node
 * has its sandbox on the host of that node, where the command of the shell
 * opens it instead, and makes it from the image of the step if it is gone;
 * so has a run of a worker that is not connected, or that does not manage
 * the sandboxes of its host, as one of an older release. It offers nothing
 * on the host of this server when Dagu never starts a sandbox there.
 */
function SandboxSignIn({
  name,
  image,
  workerId,
}: {
  name: string;
  image: string;
  workerId?: string;
}) {
  const { ts } = useI18n();
  const remoteNode = useRemoteNode();
  const namespace = useRequestNamespace();
  const shell = useShellAccess(remoteNode, namespace);
  const supported = useHostSupported(remoteNode, '');
  if (shell === null) return null;
  if (workerId && workerId !== LOCAL_WORKER) {
    const command = (
      <WorkerShellCommand
        worker={workerId}
        command={shellCommand(name, namespace, image)}
      />
    );
    if (shell !== 'open') return command;
    return (
      <WorkerSandboxLink
        worker={workerId}
        remoteNode={remoteNode}
        name={name}
        namespace={namespace}
        fallback={command}
      />
    );
  }
  if (supported === false) return null;
  if (shell === 'remote') {
    return (
      <div className="pt-1">
        <ShellCommand
          block={shell}
          remoteNode={remoteNode}
          command={shellCommand(name, namespace, image)}
        />
      </div>
    );
  }
  return (
    <div className="pt-1">
      <Button asChild variant="outline" size="xs">
        <Link
          to={sandboxPath({
            remoteNode,
            host: '',
            name,
            namespace,
            deletedNamespaceId: '',
            hostNamespaceId: '',
          })}
        >
          <Box aria-hidden="true" />
          {ts('Open the sandbox to sign in')}
        </Link>
      </Button>
    </div>
  );
}

/** The command that opens the sandbox on the host of the worker worker. */
function WorkerShellCommand({
  worker,
  command,
}: {
  worker: string;
  command: string;
}) {
  const { ts } = useI18n();
  return (
    <div className="space-y-1.5 pt-1 text-sm">
      <p className="text-muted-foreground">
        <I18nTemplate
          text="The sandbox is on the host of the worker {worker}. On that host, run:"
          values={{ worker: <code className="text-xs">{worker}</code> }}
        />
      </p>
      <CopyableBlock text={command} label={ts('Copy the command')} />
    </div>
  );
}

/**
 * Links to the page of the sandbox on the host of the worker worker, while
 * the worker is connected and manages the sandboxes of its host, or else
 * shows fallback. It shows nothing while it reads the hosts.
 */
function WorkerSandboxLink({
  worker,
  remoteNode,
  name,
  namespace,
  fallback,
}: {
  worker: string;
  remoteNode: string;
  name: string;
  namespace: string;
  fallback: ReactNode;
}) {
  const { ts } = useI18n();
  const { hosts, loading } = useSandboxHosts(remoteNode);
  if (loading) return null;
  const host = hosts.find(
    (item) => item.connected && item.workers.includes(worker)
  );
  if (!host) return fallback;
  return (
    <div className="pt-1">
      <Button asChild variant="outline" size="xs">
        <Link
          to={sandboxPath({
            remoteNode,
            host: hostID(host),
            name,
            namespace,
            deletedNamespaceId: '',
            hostNamespaceId: '',
          })}
        >
          <Box aria-hidden="true" />
          {ts('Open the sandbox to sign in')}
        </Link>
      </Button>
    </div>
  );
}
