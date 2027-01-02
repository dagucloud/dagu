// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  AlertTriangle,
  ArrowLeft,
  Box,
  Plus,
  Square,
  SquareTerminal,
  Trash2,
} from 'lucide-react';
import React from 'react';
import {
  Link,
  useLocation,
  useNavigate,
  useParams,
  useSearchParams,
} from 'react-router-dom';
import { SandboxState, type components } from '@/api/v1/schema';
import { PageControls } from '@/components/PageControls';
import {
  EmptyState,
  LoadErrorState,
  PageLoading,
} from '@/components/PageStates';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import RelativeTime from '@/components/ui/relative-time';
import Title from '@/components/ui/title';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useNamespaces } from '@/contexts/NamespaceContext';
import { useScopedRemoteNode } from '@/contexts/RemoteNodeContext';
import {
  type TerminalEnding,
  WebTerminal,
} from '@/features/terminal/WebTerminal';
import { useQuery } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { formatBytes } from '@/lib/formatBytes';
import {
  DELETED_NAMESPACE_PARAM,
  HOST_NAMESPACE_PARAM,
  linkedNamespace,
  NAMESPACE_PARAM,
} from '@/lib/namespace';
import {
  type ShellAccess,
  useHostSupported,
  useSandboxRights,
  useShellAccess,
} from '../access';
import { CopyableBlock } from '../CopyableBlock';
import { HostCheck } from '../HostCheck';
import { HostLoadError } from '../HostLoadError';
import {
  goneHost,
  hostOf,
  type SandboxHost,
  useSandboxHosts,
  WORKER_HOST_READ,
  workerHosts,
} from '../hosts';
import { NewSandboxDialog, type NewSandboxValues } from '../NewSandboxDialog';
import {
  createRequestOf,
  isSandboxName,
  isSandboxOf,
  SANDBOX_HOST_PARAM,
  sandboxesPath,
  sandboxesQuery,
  type SandboxTarget,
  useCreateSandbox,
  useSandboxes,
} from '../paths';
import {
  type PendingAction,
  SandboxActionDialog,
} from '../SandboxActionDialog';
import { NamespaceBadge, SandboxUses, StateBadge } from '../SandboxFacts';
import { inGiB } from '../settings';
import { ShellCommand, shellCommand } from '../ShellCommand';

type Sandbox = components['schemas']['Sandbox'];

// How long the output of a terminal pauses before the page reads the
// sandboxes again, while it does not show the sandbox that the terminal
// opens yet: the shell prints its prompt once it runs.
const OUTPUT_SETTLE_MS = 500;

/**
 * A session of the terminal of the page: id tells it from the one before,
 * image is the image that makes the sandbox when there is none.
 */
type TerminalSession = { id: number; image: string; ended: boolean };

/**
 * Shows one named sandbox, of the host of the server or of a worker, stops
 * and deletes it, and opens its terminal. The page opens the terminal only
 * on a click of the person, or at once after the New sandbox dialog of Dagu
 * asked for the sandbox. It reads the sandboxes when it opens, after a stop
 * or a deletion, while a terminal opens, when the terminal ends, and every
 * few seconds while one of them stops; it polls never otherwise.
 */
export default function SandboxPage(): React.ReactElement {
  const { name = '' } = useParams();
  const [searchParams] = useSearchParams();
  const remoteNode = useScopedRemoteNode();
  const { namespace: selected } = useNamespaces();
  const namespacesListed = selected !== '';
  const host = searchParams.get(SANDBOX_HOST_PARAM) ?? '';
  const deletedNamespaceId = searchParams.get(DELETED_NAMESPACE_PARAM) ?? '';
  const hostNamespaceId = deletedNamespaceId
    ? ''
    : (searchParams.get(HOST_NAMESPACE_PARAM) ?? '');
  const linked = linkedNamespace(searchParams)?.trim() ?? '';
  const namespace =
    namespacesListed && !deletedNamespaceId && !hostNamespaceId
      ? linked || selected
      : '';
  // A terminal and its session belong to one sandbox of one host: the page
  // of another starts afresh.
  return (
    <SandboxView
      key={[
        remoteNode,
        host,
        namespace,
        deletedNamespaceId,
        hostNamespaceId,
        name,
      ].join('\0')}
      target={{
        remoteNode,
        host,
        name,
        namespace,
        deletedNamespaceId,
        hostNamespaceId,
      }}
    />
  );
}

function SandboxView({
  target,
}: {
  target: SandboxTarget;
}): React.ReactElement {
  const { remoteNode } = target;
  const { t, ts } = useI18n();
  const appBar = React.useContext(AppBarContext);
  const location = useLocation();
  const navigate = useNavigate();
  const namespacesListed = useNamespaces().namespace !== '';
  const rightsOf = useSandboxRights();
  const createSandbox = useCreateSandbox();
  const access = useShellAccess(remoteNode, target.namespace);
  const { hosts, loading: hostsLoading } = useSandboxHosts(remoteNode);
  // The page names the host of the sandbox while workers have sandboxes
  // too: by its ID when no worker reports it any longer.
  const namedHost =
    hostsLoading || (workerHosts(hosts).length === 0 && !target.host)
      ? undefined
      : (hostOf(hosts, target.host) ?? goneHost(target.host));
  const [pending, setPending] = React.useState<PendingAction | null>(null);
  const [dialog, setDialog] = React.useState<NewSandboxValues | null>(null);
  const actionsHint = React.useId();
  // The New sandbox dialog of Dagu opens the page with the image to make
  // the sandbox from, and the terminal opens at once.
  const [session, setSession] = React.useState<TerminalSession | null>(() => {
    const request = createRequestOf(location.state);
    return request && { id: 1, image: request.image, ended: false };
  });

  const { setTitle } = appBar;
  React.useEffect(() => {
    setTitle(t('navigation.sandboxes'));
  }, [setTitle, t]);

  React.useEffect(() => {
    if (!createRequestOf(location.state)) return;
    // A reload of the page, or a return to it, does not make the sandbox.
    navigate(
      {
        pathname: location.pathname,
        search: location.search,
        hash: location.hash,
      },
      { replace: true, state: null }
    );
  }, [location, navigate]);

  const query = {
    params: { query: sandboxesQuery(remoteNode, target.host) },
  };
  // A person retries a read that the worker of the host did not answer.
  const retry = target.host ? WORKER_HOST_READ : undefined;
  const list = useSandboxes(query, retry);
  const check = useQuery('/sandboxes/check', query, retry);
  const sandboxes = list.data?.sandboxes ?? [];
  const sandbox = sandboxes.find((item) => isSandboxOf(item, target));
  const unsupported =
    useHostSupported(remoteNode, target.host, check.data?.supported) === false;
  // The check of this page is that of the host of the sandbox, which tells
  // of the host of the server only for a sandbox there.
  const serverSupported = useHostSupported(
    remoteNode,
    '',
    target.host ? undefined : check.data?.supported
  );
  // No shell opens in a sandbox of a namespace that the server does not
  // hold, none for a name that no sandbox can have, which an address may
  // hold, and none on a host where Dagu never starts a sandbox.
  const shell =
    target.deletedNamespaceId ||
    target.hostNamespaceId ||
    !isSandboxName(target.name) ||
    unsupported
      ? null
      : access;
  const live = session !== null && !session.ended;

  // The list shows the sandbox of an open shell running. Until it does, the
  // page reads it again each time the output of the terminal pauses, which
  // it does at the prompt of the shell.
  const { mutate: reload } = list;
  const shown = sandbox?.state === SandboxState.running;
  const settle = React.useRef<number | undefined>(undefined);
  React.useEffect(() => () => window.clearTimeout(settle.current), []);
  const onOutput = React.useCallback(() => {
    if (shown) return;
    window.clearTimeout(settle.current);
    settle.current = window.setTimeout(() => void reload(), OUTPUT_SETTLE_MS);
  }, [shown, reload]);
  const onEnd = React.useCallback(
    (ending: TerminalEnding) => {
      window.clearTimeout(settle.current);
      // A terminal that the person closed goes; one that ended otherwise
      // stays with its output, which says why.
      setSession((current) =>
        ending === 'closed' ? null : current && { ...current, ended: true }
      );
      void reload();
    },
    [reload]
  );

  const openTerminal = (image: string) =>
    setSession((current) => ({
      id: (current?.id ?? 0) + 1,
      image,
      ended: false,
    }));

  const create = (next: SandboxTarget, image: string) => {
    setDialog(null);
    if (sameSandbox(next, target)) {
      openTerminal(image);
      return;
    }
    createSandbox(next, image);
  };

  const back = (
    <Link
      to={sandboxesPath(remoteNode)}
      className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground desktop:hidden"
    >
      <ArrowLeft className="size-3" aria-hidden="true" />
      {ts('Back to sandboxes')}
    </Link>
  );

  const dialogs = (
    <>
      <SandboxActionDialog
        pending={pending}
        remoteNode={remoteNode}
        onClose={() => setPending(null)}
        onUnknown={() => void reload()}
        onDone={(done, ended) => {
          setPending(null);
          if (done.kind === 'stop' || !ended) {
            // A sandbox that still stops, also for a deletion, shows as
            // stopping.
            void reload();
          } else {
            // The list never shows the deleted sandbox again, also before
            // it reads the sandboxes anew.
            void reload(
              (data) =>
                data && {
                  ...data,
                  sandboxes: data.sandboxes.filter(
                    (item) => !isSandboxOf(item, target)
                  ),
                },
              { revalidate: true }
            );
          }
          if (done.kind === 'delete') {
            navigate(sandboxesPath(remoteNode), { replace: true });
          }
        }}
      />
      {dialog && (
        <NewSandboxDialog
          initial={dialog}
          remoteNode={remoteNode}
          hosts={hosts}
          serverSupported={serverSupported}
          onClose={() => setDialog(null)}
          onCreate={create}
        />
      )}
    </>
  );

  // A host of a worker that failed the read of the sandboxes says why once,
  // and a retry asks it for both.
  const hostFailed = !!target.host && !list.data && !!list.error;
  const hostCheck = (
    <HostCheck
      missing={check.data?.missing ?? []}
      unsupported={unsupported}
      error={hostFailed ? undefined : check.error}
      onRetry={() => void check.mutate()}
      host={namedHost}
    />
  );

  let content: React.ReactNode;
  if (!sandbox && !session) {
    let body: React.ReactNode;
    if (hostFailed) {
      body = (
        <HostLoadError
          error={list.error}
          host={namedHost?.name ?? target.host}
          onRetry={() => void Promise.all([reload(), check.mutate()])}
        />
      );
    } else if (!list.data && list.error) {
      body = (
        <LoadErrorState
          title={ts("Couldn't load the sandboxes")}
          error={list.error}
          onRetry={() => void reload()}
        />
      );
    } else if (!list.data) {
      body = <PageLoading />;
    } else {
      body = (
        <MissingSandbox
          target={target}
          remoteNode={remoteNode}
          host={namedHost}
          shell={shell}
          onCreate={() =>
            setDialog({
              host: target.host,
              name: target.name,
              namespace: target.namespace,
              image: '',
            })
          }
        />
      );
    }
    content = (
      <>
        {back}
        {hostCheck}
        {body}
      </>
    );
  } else {
    const rights = sandbox ? rightsOf(sandbox) : { stop: false, delete: false };
    content = (
      <>
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="min-w-0 flex-1 basis-64 space-y-1">
            {back}
            <div className="flex flex-wrap items-center gap-2 empty:hidden">
              <Title
                className="break-all font-mono"
                badge={
                  sandbox ? (
                    <StateBadge sandbox={sandbox} />
                  ) : (
                    <Badge variant="info">{ts('Not created yet')}</Badge>
                  )
                }
              >
                {target.name}
              </Title>
            </div>
          </div>
          {sandbox && (rights.stop || rights.delete) && (
            <div className="flex flex-col items-start gap-1 sm:items-end">
              <PageControls className="flex gap-2">
                {rights.stop && (
                  <Button
                    size="sm"
                    disabled={live || sandbox.state !== SandboxState.running}
                    aria-describedby={live ? actionsHint : undefined}
                    onClick={() =>
                      setPending({
                        kind: 'stop',
                        sandbox,
                        host: target.host,
                        hostName: namedHost?.name,
                      })
                    }
                  >
                    <Square className="h-4 w-4" />
                    {ts('Stop')}
                  </Button>
                )}
                {rights.delete && (
                  <Button
                    size="sm"
                    variant="destructive"
                    disabled={live}
                    aria-describedby={live ? actionsHint : undefined}
                    onClick={() =>
                      setPending({
                        kind: 'delete',
                        sandbox,
                        host: target.host,
                        hostName: namedHost?.name,
                      })
                    }
                  >
                    <Trash2 className="h-4 w-4" />
                    {ts('Delete')}
                  </Button>
                )}
              </PageControls>
              {live && (
                <p id={actionsHint} className="text-xs text-muted-foreground">
                  {ts('Close the terminal to stop or delete the sandbox.')}
                </p>
              )}
            </div>
          )}
        </div>
        {hostCheck}
        {sandbox?.unsaved && <UnsavedNote reason={sandbox.unsaved} />}
        {sandbox && (
          <SandboxDetails
            sandbox={sandbox}
            host={namedHost}
            namespacesListed={namespacesListed}
            remoteNode={remoteNode}
          />
        )}
        <TerminalSection
          target={target}
          sandbox={sandbox}
          remoteNode={remoteNode}
          host={namedHost}
          shell={shell}
          session={session}
          onOpen={() => openTerminal(sandbox?.image ?? session?.image ?? '')}
          onRetry={() =>
            setDialog({
              host: target.host,
              name: target.name,
              namespace: target.namespace,
              image: session?.image ?? '',
            })
          }
          onOutput={onOutput}
          onEnd={onEnd}
        />
        {sandbox &&
          !sandbox.deletedNamespaceId &&
          !sandbox.hostNamespaceId &&
          !unsupported && (
            <SandboxYAML sandbox={sandbox} namespace={target.namespace} />
          )}
      </>
    );
  }

  // The dialogs keep their place whichever content shows: an open one keeps
  // what the person typed when the sandbox appears or goes.
  return (
    <div className="flex flex-col gap-4">
      {content}
      {dialogs}
    </div>
  );
}

/**
 * Says that the kept files of a stopped sandbox may lack changes that
 * steps made, and why, as the step that starts it next hears too.
 */
function UnsavedNote({ reason }: { reason: string }): React.ReactElement {
  const { ts } = useI18n();
  return (
    <section
      aria-labelledby="sandbox-unsaved"
      className="rounded-md border border-warning/30 bg-warning/10 p-3"
    >
      <div className="flex min-w-0 items-start gap-2">
        <AlertTriangle
          className="mt-0.5 h-4 w-4 shrink-0 text-warning"
          aria-hidden="true"
        />
        <div className="min-w-0 flex-1 text-sm">
          <h2
            id="sandbox-unsaved"
            className="text-sm font-medium text-foreground"
          >
            {ts('Its kept files may lack changes that steps made')}
          </h2>
          <p className="break-words text-muted-foreground">{reason}</p>
        </div>
      </div>
    </section>
  );
}

/** Whether a and b name the same sandbox of a namespace that exists. */
function sameSandbox(a: SandboxTarget, b: SandboxTarget): boolean {
  return (
    !a.deletedNamespaceId &&
    !b.deletedNamespaceId &&
    !a.hostNamespaceId &&
    !b.hostNamespaceId &&
    a.remoteNode === b.remoteNode &&
    a.host === b.host &&
    a.name === b.name &&
    a.namespace.toLowerCase() === b.namespace.toLowerCase()
  );
}

/**
 * The facts of a sandbox, and the steps that use it now. host, set where
 * the page names it, is the host of the sandbox.
 */
function SandboxDetails({
  sandbox,
  host,
  namespacesListed,
  remoteNode,
}: {
  sandbox: Sandbox;
  host: SandboxHost | undefined;
  namespacesListed: boolean;
  remoteNode: string;
}): React.ReactElement {
  const { ts } = useI18n();
  return (
    <section className="card-obsidian p-3">
      <dl className="grid gap-x-6 gap-y-2 text-sm sm:grid-cols-[max-content_1fr]">
        {host && (
          <Detail label={ts('Host')}>
            <span className="inline-flex flex-wrap items-center gap-1.5">
              <span className="break-all">{host.name}</span>
              {host.server && (
                <Badge variant="outline" size="sm">
                  {ts('This server')}
                </Badge>
              )}
            </span>
          </Detail>
        )}
        {namespacesListed && (
          <Detail label={ts('Namespace')}>
            <span className="inline-flex flex-wrap items-center gap-1.5">
              {sandbox.namespace}
              <NamespaceBadge sandbox={sandbox} />
            </span>
          </Detail>
        )}
        <Detail label={ts('Image')}>
          <span className="font-mono">{sandbox.image}</span>
        </Detail>
        <Detail label={ts('Digest')}>
          <span className="break-all font-mono text-xs text-muted-foreground">
            {sandbox.digest}
          </span>
        </Detail>
        <Detail label={ts('CPUs')}>{sandbox.cpus ?? '—'}</Detail>
        <Detail label={ts('Memory')}>
          {sandbox.memory === undefined ? '—' : `${inGiB(sandbox.memory)} GiB`}
        </Detail>
        <Detail label={ts('Disk')}>
          {sandbox.disk === undefined ? '—' : `${inGiB(sandbox.disk)} GiB`}
        </Detail>
        <Detail label={ts('Size')}>
          {sandbox.size > 0 ? formatBytes(sandbox.size) : '—'}
        </Detail>
        <Detail label={ts('Last use')}>
          <RelativeTime timestamp={sandbox.lastUsed} fallback={ts('Never')} />
        </Detail>
        <Detail label={ts('Used by')}>
          <SandboxUses
            sandbox={sandbox}
            namespacesListed={namespacesListed}
            remoteNode={remoteNode}
          />
        </Detail>
      </dl>
    </section>
  );
}

function Detail({
  label,
  children,
}: {
  label: string;
  children: React.ReactNode;
}): React.ReactElement {
  return (
    <>
      <dt className="text-muted-foreground">{label}</dt>
      <dd className="min-w-0 whitespace-normal break-words">{children}</dd>
    </>
  );
}

/**
 * The terminal of the sandbox: the open session, the button that opens
 * one, or the command of the shell where the web terminal cannot open it.
 */
function TerminalSection({
  target,
  sandbox,
  remoteNode,
  host,
  shell,
  session,
  onOpen,
  onRetry,
  onOutput,
  onEnd,
}: {
  target: SandboxTarget;
  sandbox: Sandbox | undefined;
  remoteNode: string;
  host: SandboxHost | undefined;
  shell: ShellAccess;
  session: TerminalSession | null;
  onOpen: () => void;
  onRetry: () => void;
  onOutput: () => void;
  onEnd: (ending: TerminalEnding) => void;
}): React.ReactElement | null {
  const { ts } = useI18n();
  if (shell === null) return null;
  let body: React.ReactNode;
  if (shell !== 'open') {
    body = (
      <ShellCommand
        block={shell}
        remoteNode={remoteNode}
        host={target.host ? (host?.name ?? target.host) : undefined}
        command={shellCommand(target.name, target.namespace)}
      />
    );
  } else if (session) {
    const params: Record<string, string> = { sandbox: target.name };
    if (target.host) params[SANDBOX_HOST_PARAM] = target.host;
    if (target.namespace) params[NAMESPACE_PARAM] = target.namespace;
    if (session.image) params.image = session.image;
    body = (
      <WebTerminal
        key={session.id}
        params={params}
        // A sandbox that the terminal did not make is made anew from the
        // dialog, where the image can change.
        reopenLabel={sandbox ? undefined : ts('Try again')}
        onReopen={sandbox ? onOpen : onRetry}
        onOutput={onOutput}
        onEnd={onEnd}
        className="h-[28rem]"
      />
    );
  } else {
    body = (
      <div>
        <Button size="sm" variant="primary" onClick={onOpen}>
          <SquareTerminal className="h-4 w-4" />
          {ts('Open terminal')}
        </Button>
      </div>
    );
  }
  return (
    <section aria-labelledby="sandbox-terminal" className="space-y-2">
      <h2 id="sandbox-terminal" className="text-sm font-semibold">
        {ts('Terminal')}
      </h2>
      {body}
    </section>
  );
}

/** The field of a step or a DAG that runs it in the sandbox, to copy. */
function SandboxYAML({
  sandbox,
  namespace,
}: {
  sandbox: Sandbox;
  namespace: string;
}): React.ReactElement {
  const { ts } = useI18n();
  return (
    <section aria-labelledby="sandbox-yaml" className="space-y-2">
      <h2 id="sandbox-yaml" className="text-sm font-semibold">
        {ts('Use it in a DAG')}
      </h2>
      <p className="text-xs text-muted-foreground">
        {namespace
          ? ts(
              'A step of a DAG in the namespace {namespace} with this field runs in this sandbox. On the DAG, the field is for every step.',
              { namespace }
            )
          : ts(
              'A step with this field runs in this sandbox. On the DAG, the field is for every step.'
            )}
      </p>
      <CopyableBlock text={sandboxField(sandbox)} label={ts('Copy YAML')} />
    </section>
  );
}

/**
 * The field sandbox of sandbox, in YAML. Its texts are quoted: YAML reads
 * a name such as 123 or true as no text.
 */
function sandboxField(sandbox: Sandbox): string {
  const name = JSON.stringify(sandbox.name);
  const image = JSON.stringify(sandbox.image);
  return `sandbox: { name: ${name}, image: ${image} }`;
}

/**
 * Says that the namespace has no sandbox of the name, and offers to make
 * it: in the web terminal, or with the command of the shell on its host.
 */
function MissingSandbox({
  target,
  remoteNode,
  host,
  shell,
  onCreate,
}: {
  target: SandboxTarget;
  remoteNode: string;
  host: SandboxHost | undefined;
  shell: ShellAccess;
  onCreate: () => void;
}): React.ReactElement {
  const { ts } = useI18n();
  let description = host
    ? ts('The host {host} has no sandbox of this name.', { host: host.name })
    : ts('This host has no sandbox of this name.');
  if (!isSandboxName(target.name)) {
    description = ts(
      'Names of sandboxes have 1 to 63 lowercase letters, digits, and -, starting with a letter or a digit.'
    );
  } else if (target.deletedNamespaceId) {
    description = ts('The deleted namespace has no sandbox of this name.');
  } else if (target.namespace) {
    description = ts('The namespace {namespace} has no sandbox of this name.', {
      namespace: target.namespace,
    });
  }
  let action: React.ReactNode = null;
  if (shell === 'open') {
    action = (
      <Button variant="primary" onClick={onCreate}>
        <Plus className="h-4 w-4" />
        {ts('Create sandbox {name}', { name: target.name })}
      </Button>
    );
  } else if (shell) {
    action = (
      <div className="w-full max-w-lg text-left">
        <ShellCommand
          block={shell}
          remoteNode={remoteNode}
          host={target.host ? (host?.name ?? target.host) : undefined}
          command={shellCommand(target.name, target.namespace)}
        />
      </div>
    );
  }
  return (
    <EmptyState
      headingLevel={1}
      icon={<Box />}
      title={ts('No sandbox named {name}', { name: target.name })}
      description={description}
      action={action}
    />
  );
}
