// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Box, KeyRound } from 'lucide-react';
import { type ReactNode, useState } from 'react';
import { Link } from 'react-router-dom';
import { NodeStatus, SandboxLimit, type components } from '@/api/v1/schema';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { useRequestNamespace } from '@/contexts/NamespaceContext';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { sameNetworkEntry } from '@/features/visual-editor/doc';
import {
  entryWritten,
  type NetworkPlaces,
} from '@/features/visual-editor/inspector/sections/sandbox/stepSandbox';
import { I18nTemplate } from '@/i18n/I18nTemplate';
import { useI18n } from '@/i18n/I18nProvider';
import { isHarnessStep } from '@/lib/harness-step';
import { useHostSupported, useShellAccess } from '@/pages/sandboxes/access';
import { CopyableBlock } from '@/pages/sandboxes/CopyableBlock';
import { hostID, useSandboxHosts } from '@/pages/sandboxes/hosts';
import { sandboxPath } from '@/pages/sandboxes/paths';
import { ShellCommand, shellCommand } from '@/pages/sandboxes/ShellCommand';
import { SignInDialog } from '@/pages/sandboxes/SignInDialog';
import type { SignInTarget } from '@/pages/sandboxes/useSignIns';
import type { ApiNode } from '../contracts';
import { useStepNetwork, type NetworkEditor } from './useSandboxNetwork';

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
 * refused. With editor, a refused destination that an entry of network
 * allows has a button that adds the entry to the document of the editor,
 * or says from when the entry that the document has counts. A
 * `harness.run` step that failed because its CLI had no sign-in offers an
 * admin the sign-in of that CLI, after which it calls retry, when given,
 * and one that failed otherwise in a named sandbox the page of that
 * sandbox, whose terminal signs its CLI in. workerId is the worker of the
 * run, on whose host the sandbox is.
 */
export function StepSandbox({
  node,
  sandbox,
  workerId,
  editor = null,
  retry,
}: {
  node: ApiNode;
  sandbox: NodeSandbox;
  workerId?: string;
  editor?: NetworkEditor | null;
  retry?: () => void;
}) {
  const { ts } = useI18n();
  const limits = sandbox.limits ?? [];
  const refused = sandbox.refused ?? [];
  const notSignedIn = sandbox.notSignedIn ?? [];
  const failed = isHarnessStep(node.step) && node.status === NodeStatus.Failed;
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
      {refused.length > 0 && (
        <RefusedList
          stepName={node.step.name}
          refused={refused}
          allowedBy={sandbox.allowedBy ?? {}}
          editor={editor}
        />
      )}
      {failed && notSignedIn.length > 0 && (
        <StepSignIn clis={notSignedIn} workerId={workerId} retry={retry} />
      )}
      {failed && notSignedIn.length === 0 && sandbox.name && (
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

/** Why the details of a step offer no entry for its refused destinations. */
const NO_ENTRY: Record<Exclude<NetworkPlaces['kind'], 'places'>, string> = {
  shared:
    'This sandbox shares YAML through an anchor, alias or merge key. Edit it in YAML.',
  unreadable: 'Edit the network of this sandbox in YAML.',
  action: 'The action of this step decides its sandbox.',
  template:
    'A custom action of this workflow can describe this sandbox too. Edit its network in YAML.',
  elsewhere: 'This workflow does not describe the sandbox of this step.',
};

function RefusedList({
  stepName,
  refused,
  allowedBy,
  editor,
}: {
  stepName: string;
  refused: string[];
  /** The entry of network that allows each refused destination that one does. */
  allowedBy: Record<string, string>;
  editor: NetworkEditor | null;
}) {
  const { ts } = useI18n();
  const [all, setAll] = useState(false);
  const allowable = refused.some((destination) => allowedBy[destination]);
  const network = useStepNetwork(allowable ? editor : null, stepName);
  const places = network?.places ?? null;
  const shown = all ? refused : refused.slice(0, REFUSED_SHOWN);
  return (
    <div>
      <div>
        {ts('Refused destinations ({count})', { count: refused.length })}
      </div>
      <ul className="font-mono text-foreground/80">
        {shown.map((destination) => {
          const entry = allowedBy[destination];
          return (
            <li
              key={destination}
              className="flex flex-wrap items-center gap-x-2 break-words"
            >
              <span className="min-w-0 break-words">{destination}</span>
              {entry && network && places?.kind === 'places' && (
                <>
                  {!sameNetworkEntry(entry, destination) && (
                    <span className="min-w-0 break-words">→ {entry}</span>
                  )}
                  {entryWritten(places.places, entry) ? (
                    <span className="font-sans text-muted-foreground">
                      {ts(
                        network.unsaved
                          ? 'Allowed after you save'
                          : 'Allowed from the next run'
                      )}
                    </span>
                  ) : (
                    <Button
                      type="button"
                      variant="outline"
                      size="xs"
                      className="font-sans"
                      aria-label={ts('Allow {entry}', { entry })}
                      onClick={() => network.allow(entry)}
                    >
                      {ts('Allow')}
                    </Button>
                  )}
                </>
              )}
            </li>
          );
        })}
      </ul>
      {places && places.kind !== 'places' && <p>{ts(NO_ENTRY[places.kind])}</p>}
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

/**
 * Offers a button per agent CLI of the step that had no sign-in, which
 * signs it in for the namespace of the run on the host where the step ran:
 * that of the node, or of the worker of a run on a worker. A run of a
 * worker that is not connected, or that does not manage the sandboxes of
 * its host, as one of an older release, points to the command that the
 * error of the step names instead. Once the CLI is signed in, retry retries
 * the step, when given and when the sign-in runs in the terminal of the UI,
 * which sees it end.
 */
function StepSignIn({
  clis,
  workerId,
  retry,
}: {
  clis: string[];
  workerId?: string;
  retry?: () => void;
}) {
  const remoteNode = useRemoteNode();
  const namespace = useRequestNamespace();
  const access = useShellAccess(remoteNode, namespace);
  if (access === null) return null;
  // Where the terminal cannot open, the dialog gives the command, whose
  // sign-in it never sees end.
  const retryAfter = access === 'open' ? retry : undefined;
  if (workerId && workerId !== LOCAL_WORKER) {
    return (
      <WorkerSignIn
        clis={clis}
        worker={workerId}
        remoteNode={remoteNode}
        namespace={namespace}
        retry={retryAfter}
      />
    );
  }
  return (
    <SignInButtons
      clis={clis}
      remoteNode={remoteNode}
      namespace={namespace}
      host=""
      retry={retryAfter}
    />
  );
}

/**
 * The buttons that sign clis in on the host of the worker worker while it
 * is connected and manages the sandboxes of its host, or else where the
 * command to run there is. It shows nothing while it reads the hosts.
 */
function WorkerSignIn({
  clis,
  worker,
  remoteNode,
  namespace,
  retry,
}: {
  clis: string[];
  worker: string;
  remoteNode: string;
  namespace: string;
  retry?: () => void;
}) {
  const { hosts, loading } = useSandboxHosts(remoteNode);
  if (loading) return null;
  const host = hosts.find(
    (item) => item.connected && item.workers.includes(worker)
  );
  if (!host) {
    return <WorkerSignInCommand worker={worker} />;
  }
  return (
    <SignInButtons
      clis={clis}
      remoteNode={remoteNode}
      namespace={namespace}
      host={hostID(host)}
      hostName={host.name}
      retry={retry}
    />
  );
}

/**
 * A button per CLI of clis that opens the sign-in for namespace on host.
 * With retry, a dialog that closes signed in calls it.
 */
function SignInButtons({
  clis,
  remoteNode,
  namespace,
  host,
  hostName,
  retry,
}: {
  clis: string[];
  remoteNode: string;
  namespace: string;
  host: string;
  hostName?: string;
  retry?: () => void;
}) {
  const { ts } = useI18n();
  const [target, setTarget] = useState<SignInTarget | null>(null);
  return (
    <div className="flex flex-wrap gap-1.5 pt-1">
      {clis.map((cli) => (
        <Button
          key={cli}
          variant="outline"
          size="xs"
          onClick={() =>
            setTarget({ remoteNode, host, hostName, namespace, cli })
          }
        >
          <KeyRound aria-hidden="true" />
          {!retry
            ? ts('Sign in {cli}', { cli })
            : clis.length === 1
              ? ts('Sign in and retry')
              : ts('Sign in {cli} and retry', { cli })}
        </Button>
      ))}
      {target && (
        <SignInDialog
          target={target}
          retry={retry ? 'onClose' : 'manual'}
          onClose={(signedIn) => {
            setTarget(null);
            if (signedIn) retry?.();
          }}
        />
      )}
    </div>
  );
}

/**
 * Points to the command that the error of the step names, which signs its
 * CLI in on the host of the worker worker, which the server cannot reach:
 * only that error knows how that host names the namespace.
 */
function WorkerSignInCommand({ worker }: { worker: string }) {
  return (
    <p className="pt-1 text-sm text-muted-foreground">
      <I18nTemplate
        text="The step ran on the host of the worker {worker}, which this server cannot reach now. On that host, run the command that the error of the step names."
        values={{ worker: <code className="text-xs">{worker}</code> }}
      />
    </p>
  );
}
