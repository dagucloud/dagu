// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { Link } from 'react-router-dom';
import { Button } from '@/components/ui/button';
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select';
import { useNamespaces } from '@/contexts/NamespaceContext';
import { useClient, useQuery } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { selectableNamespaces } from '@/lib/namespace';
import { getQueryErrorMessage } from '@/lib/queryErrors';
import { useShellAccess } from './access';
import {
  canMakeOn,
  hostID,
  hostOf,
  type SandboxHost,
  WORKER_HOST_READ,
  workerHosts,
} from './hosts';
import {
  isSandboxName,
  isSandboxOf,
  sandboxesQuery,
  sandboxPath,
  type SandboxTarget,
} from './paths';
import { inGiB, newSandboxSizes } from './settings';
import { ShellCommand, shellCommand } from './ShellCommand';

/** What the dialog starts with. */
export type NewSandboxValues = {
  /** The ID of the host of a worker; empty for the server's. */
  host: string;
  name: string;
  /** Empty on a node that lists none. */
  namespace: string;
  image: string;
};

/**
 * Asks for the name, the image, the namespace, and, while workers have
 * sandboxes too, the host of a new sandbox, and passes them to onCreate,
 * which makes the sandbox and opens its terminal. A name that a sandbox of
 * the namespace on the host has is refused, with a link to its page: the
 * dialog reads the sandboxes of the host when it opens and again before
 * onCreate. It shows the defaults with which the host makes the sandbox,
 * which it reads for each host picked. While the web terminal cannot open
 * the shell, the dialog gives the command that makes the sandbox on its
 * host instead.
 */
export function NewSandboxDialog({
  initial,
  remoteNode,
  hosts,
  serverSupported,
  onClose,
  onCreate,
}: {
  initial: NewSandboxValues;
  remoteNode: string;
  /** The hosts of the node, the server's first; empty for it alone. */
  hosts: SandboxHost[];
  /** Whether Dagu ever starts a sandbox on the host of the server. */
  serverSupported: boolean | undefined;
  onClose: () => void;
  onCreate: (target: SandboxTarget, image: string) => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const client = useClient();
  const { namespaces, namespace: selected } = useNamespaces();
  const namespacesListed = selected !== '';
  const [host, setHost] = React.useState(initial.host);
  const [name, setName] = React.useState(initial.name);
  const [image, setImage] = React.useState(initial.image);
  const [namespace, setNamespace] = React.useState(initial.namespace);
  const [submitted, setSubmitted] = React.useState(false);
  const [checking, setChecking] = React.useState(false);
  const [error, setError] = React.useState<string | null>(null);
  const access = useShellAccess(remoteNode, namespace);
  const query = { params: { query: sandboxesQuery(remoteNode, host) } };
  // Create reads the sandboxes again, and says why a worker did not answer.
  const list = useQuery(
    '/sandboxes',
    query,
    host
      ? { revalidateOnMount: true, ...WORKER_HOST_READ }
      : { revalidateOnMount: true }
  );
  const defaults = useQuery(
    '/sandboxes/settings',
    query,
    host ? WORKER_HOST_READ : undefined
  ).data;
  const sizes = defaults && newSandboxSizes(defaults);
  const nameHintId = React.useId();
  const nameId = React.useId();
  const imageId = React.useId();
  const imageHintId = React.useId();
  const choices = workerHosts(hosts).length > 0 ? hosts : [];
  const picked = hostOf(hosts, host);
  // A worker host is named where the command of the shell runs.
  const workerHost = host ? (picked?.name ?? host) : undefined;

  const target: SandboxTarget = {
    remoteNode,
    host,
    name,
    namespace: namespacesListed ? namespace : '',
    deletedNamespaceId: '',
    hostNamespaceId: '',
  };
  const invalid = !isSandboxName(name);
  // A name is flagged once it is typed, also where no Create checks it.
  const flagged = invalid && (submitted || name !== '');
  const existing = (list.data?.sandboxes ?? []).some((sandbox) =>
    isSandboxOf(sandbox, target)
  );

  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    setSubmitted(true);
    if (invalid || existing || access !== 'open' || checking) return;
    setChecking(true);
    setError(null);
    // A step may have made the sandbox since the dialog read the sandboxes.
    try {
      const { data, error: apiError } = await client.GET('/sandboxes', query);
      if (!data) {
        setError(
          getQueryErrorMessage(apiError, ts("Couldn't load the sandboxes"))
        );
        return;
      }
      await list.mutate(data, { revalidate: false });
      if (data.sandboxes.some((sandbox) => isSandboxOf(sandbox, target))) {
        return;
      }
    } catch (err) {
      setError(getQueryErrorMessage(err, ts("Couldn't load the sandboxes")));
      return;
    } finally {
      setChecking(false);
    }
    onCreate(target, image.trim());
  };

  return (
    <Dialog open onOpenChange={(next) => !next && !checking && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <form
          onSubmit={(event) => void submit(event)}
          className="min-w-0 space-y-4"
          noValidate
        >
          <DialogHeader>
            <DialogTitle>{ts('New sandbox')}</DialogTitle>
            <DialogDescription>
              {ts(
                'Dagu makes the sandbox and opens a terminal in it, where you can install tools or sign a CLI in.'
              )}
            </DialogDescription>
          </DialogHeader>
          <div className="space-y-1.5">
            <Label htmlFor={nameId}>{ts('Name')}</Label>
            <Input
              id={nameId}
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="dev"
              aria-describedby={nameHintId}
              aria-invalid={flagged || existing || undefined}
              autoComplete="off"
              spellCheck={false}
              className="font-mono"
              autoFocus
            />
            {existing ? (
              <p
                id={nameHintId}
                role="alert"
                className="text-xs text-destructive"
              >
                {ts('A sandbox of this name exists.')}{' '}
                <Link
                  to={sandboxPath(target)}
                  onClick={onClose}
                  className="font-medium text-primary hover:underline"
                >
                  {ts('Open its page')}
                </Link>
              </p>
            ) : (
              <p
                id={nameHintId}
                className={
                  flagged
                    ? 'text-xs text-destructive'
                    : 'text-xs text-muted-foreground'
                }
              >
                {ts(
                  '1 to 63 lowercase letters, digits, and -, starting with a letter or a digit.'
                )}
              </p>
            )}
          </div>
          <div className="space-y-1.5">
            <Label htmlFor={imageId}>{ts('Image')}</Label>
            <Input
              id={imageId}
              value={image}
              onChange={(e) => setImage(e.target.value)}
              placeholder={defaults?.defaultImage.value}
              autoComplete="off"
              spellCheck={false}
              aria-describedby={imageHintId}
              className="font-mono"
            />
            <p id={imageHintId} className="text-xs text-muted-foreground">
              {defaults
                ? ts('Empty for {image}, the default of this host.', {
                    image: defaults.defaultImage.value,
                  })
                : ts('Empty for the default image of the host.')}
            </p>
          </div>
          {choices.length > 0 && (
            <div className="space-y-1.5">
              <Label>{ts('Host')}</Label>
              <Select
                value={picked?.id ?? ''}
                disabled={checking}
                onValueChange={(id) => {
                  const choice = choices.find((item) => item.id === id);
                  if (choice) setHost(hostID(choice));
                }}
              >
                <SelectTrigger aria-label={ts('Host')} className="w-full">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {choices.map((choice) => (
                    <SelectItem
                      key={choice.id}
                      value={choice.id}
                      disabled={!canMakeOn(choice, serverSupported)}
                    >
                      <HostChoice host={choice} />
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          )}
          {namespacesListed && (
            <div className="space-y-1.5">
              <Label>{ts('Namespace')}</Label>
              <Select value={namespace} onValueChange={setNamespace}>
                <SelectTrigger aria-label={ts('Namespace')} className="w-full">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {selectableNamespaces(namespaces).map((p) => (
                    <SelectItem key={p.name} value={p.name}>
                      {p.displayName}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          )}
          {sizes && (
            <p className="text-xs text-muted-foreground">
              {ts(
                'Its sizes are the defaults of this host: CPUs {cpus}, memory {memory} GiB, disk {disk} GiB.',
                {
                  cpus: sizes.cpus,
                  memory: inGiB(sizes.memory),
                  disk: inGiB(sizes.disk),
                }
              )}
            </p>
          )}
          {access !== null && access !== 'open' && (
            <ShellCommand
              block={access}
              remoteNode={remoteNode}
              host={workerHost}
              command={shellCommand(
                invalid ? 'NAME' : name,
                target.namespace,
                image.trim()
              )}
            />
          )}
          {error && (
            <p role="alert" className="text-xs text-destructive">
              {error}
            </p>
          )}
          <DialogFooter>
            <Button
              type="button"
              variant="ghost"
              disabled={checking}
              onClick={onClose}
            >
              {access === 'open' ? ts('Cancel') : ts('Close')}
            </Button>
            {access === 'open' && (
              <Button
                type="submit"
                variant="primary"
                disabled={existing || checking}
              >
                {ts('Create')}
              </Button>
            )}
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

/** A host to pick, with why no sandbox can be made on it now. */
function HostChoice({ host }: { host: SandboxHost }): React.ReactElement {
  const { ts } = useI18n();
  let note = '';
  if (host.server) note = ts('This server');
  else if (!host.connected) note = ts('Not connected');
  else if (!host.ready) note = ts('Cannot run sandboxes');
  return (
    <span>
      {host.name}
      {note && <span className="text-muted-foreground"> · {note}</span>}
    </span>
  );
}
