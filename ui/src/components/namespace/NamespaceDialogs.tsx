// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { ArchiveRestore, Check, Loader2, Trash2, X } from 'lucide-react';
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
import { AppBarContext } from '@/contexts/AppBarContext';
import { useClient } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import type { Namespace } from '@/lib/namespace';
import { getQueryErrorMessage } from '@/lib/queryErrors';
import { fetchWithTimeout, RequestTimeoutError } from '@/lib/requestTimeout';
import {
  displayNameTooLong,
  MAX_DISPLAY_NAME_LENGTH,
  nameProblem,
  suggestNamespaceName,
  type NameProblem,
} from './namespaceName';

// A delete waits until every server, scheduler, and coordinator has let go
// of the namespace, up to 45 seconds, and the server answers within its write
// timeout of 60 seconds.
const DELETE_TIMEOUT_MS = 65_000;

type Translate = ReturnType<typeof useI18n>['ts'];

/** The text that tells why a request failed: the server's when it has one. */
function failureText(error: unknown, ts: Translate): string {
  if (error instanceof RequestTimeoutError) {
    return ts(
      'The server did not answer in time. Reload the page to see whether the change was made.'
    );
  }
  return getQueryErrorMessage(error, ts('The request failed.'));
}

function useRemoteNode(): string {
  return React.useContext(AppBarContext).selectedRemoteNode || 'local';
}

function DialogError({ message }: { message: string | null }) {
  if (!message) return null;
  return (
    <div
      role="alert"
      className="whitespace-pre-wrap break-words rounded-md bg-destructive/10 p-3 text-sm text-destructive"
    >
      {message}
    </div>
  );
}

function problemText(problem: NameProblem, ts: Translate): string {
  switch (problem.message) {
    case 'empty':
      return ts('Enter a name.');
    case 'pattern':
      return ts(
        'Use 1 to 64 ASCII letters, digits, "-", and "_", starting with a letter or digit.'
      );
    case 'device':
      return ts(
        '"{name}" is a Windows device name, which no directory can have.',
        {
          name: problem.name,
        }
      );
    case 'reserved':
      return ts('"default" is the name of the default namespace.');
    case 'taken':
      return ts('A namespace named "{name}" exists.', { name: problem.name });
  }
}

type CreateNamespaceDialogProps = {
  open: boolean;
  /** The namespaces that exist, whose names a new namespace cannot take. */
  namespaces: Namespace[];
  onClose: () => void;
  onCreated: (namespace: Namespace) => void;
};

/**
 * Creates a namespace. The name follows the display name until the admin
 * types one, and the dialog stays open with the server's error when the
 * create fails.
 */
export function CreateNamespaceDialog({
  open,
  namespaces,
  onClose,
  onCreated,
}: CreateNamespaceDialogProps): React.ReactElement {
  const { ts } = useI18n();
  const client = useClient();
  const remoteNode = useRemoteNode();
  const [displayName, setDisplayName] = React.useState('');
  const [name, setName] = React.useState('');
  const [nameTyped, setNameTyped] = React.useState(false);
  const [submitted, setSubmitted] = React.useState(false);
  const [submitting, setSubmitting] = React.useState(false);
  const [error, setError] = React.useState<string | null>(null);
  const nameHintId = React.useId();
  const displayNameHintId = React.useId();

  const taken = React.useMemo(
    () => namespaces.map((p) => p.name),
    [namespaces]
  );

  React.useEffect(() => {
    if (!open) return;
    setDisplayName('');
    setName('');
    setNameTyped(false);
    setSubmitted(false);
    setSubmitting(false);
    setError(null);
  }, [open]);

  const problem = nameProblem(name, taken);
  // An empty name is pointed out only once the admin tries to create.
  const shownProblem =
    problem && (problem.message !== 'empty' || submitted) ? problem : null;
  const displayNameLong = displayNameTooLong(displayName);
  // A display name that gives no name, such as one in Japanese, asks the
  // admin to type the name.
  const needsTypedName = !nameTyped && name === '' && displayName.trim() !== '';

  const changeDisplayName = (value: string) => {
    setDisplayName(value);
    if (!nameTyped) setName(suggestNamespaceName(value, taken));
  };

  const changeName = (value: string) => {
    setName(value);
    // Emptied, the name follows the display name again from its next change.
    setNameTyped(value !== '');
  };

  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    setSubmitted(true);
    if (problem || displayNameLong || submitting) return;
    setSubmitting(true);
    setError(null);
    try {
      const { data, error: apiError } = await client.POST('/namespaces', {
        params: { query: { remoteNode } },
        body: { name, displayName: displayName.trim() },
      });
      if (apiError || !data) {
        setError(failureText(apiError, ts));
        return;
      }
      onCreated(data);
    } catch (err) {
      setError(failureText(err, ts));
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => !next && !submitting && onClose()}
    >
      <DialogContent className="sm:max-w-lg" hideCloseButton={submitting}>
        <DialogHeader>
          <DialogTitle>{ts('New namespace')}</DialogTitle>
          <DialogDescription>
            {ts(
              'A namespace has its own DAGs, runs, settings, and access. Pages show its display name.'
            )}
          </DialogDescription>
        </DialogHeader>
        <form onSubmit={submit} className="space-y-4" noValidate>
          <div className="space-y-1.5">
            <Label htmlFor="namespace-display-name">{ts('Display name')}</Label>
            <Input
              id="namespace-display-name"
              value={displayName}
              onChange={(e) => changeDisplayName(e.target.value)}
              placeholder={ts('Payments Team')}
              aria-describedby={displayNameHintId}
              aria-invalid={displayNameLong || undefined}
              autoFocus
            />
            <p
              id={displayNameHintId}
              className={
                displayNameLong
                  ? 'text-xs text-destructive'
                  : 'text-xs text-muted-foreground'
              }
            >
              {displayNameLong
                ? ts('Use at most {count} characters.', {
                    count: MAX_DISPLAY_NAME_LENGTH,
                  })
                : ts('Pages show it. You can change it later.')}
            </p>
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="namespace-name">{ts('Name')}</Label>
            <Input
              id="namespace-name"
              value={name}
              onChange={(e) => changeName(e.target.value)}
              // No example while the admin must make up the name.
              placeholder={needsTypedName ? undefined : 'payments-team'}
              aria-describedby={nameHintId}
              aria-invalid={shownProblem ? true : undefined}
              autoComplete="off"
              spellCheck={false}
              className="font-mono"
            />
            <div id={nameHintId} className="space-y-1 text-xs">
              {shownProblem ? (
                <p className="text-destructive">
                  {problemText(shownProblem, ts)}
                </p>
              ) : needsTypedName ? (
                <p className="text-foreground">
                  {ts(
                    'The display name has no ASCII letters or digits to make a name from. Type a name.'
                  )}
                </p>
              ) : null}
              <p className="text-muted-foreground">
                {ts(
                  'Links, API calls, the CLI, and the namespace’s directory use the name. It cannot change later.'
                )}
              </p>
            </div>
          </div>
          <p className="text-xs text-muted-foreground">
            {ts(
              'When the namespaces directory already has a directory of this name, such as one a git checkout brought, its DAG files, base config, and wiki become the namespace’s.'
            )}
          </p>
          <DialogError message={error} />
          <DialogFooter>
            <Button
              type="button"
              variant="ghost"
              onClick={onClose}
              disabled={submitting}
            >
              <X className="h-4 w-4" />
              {ts('Cancel')}
            </Button>
            <Button
              type="submit"
              variant="primary"
              disabled={submitting || displayNameLong || !!shownProblem}
            >
              {submitting ? (
                <Loader2 className="h-4 w-4 animate-spin" />
              ) : (
                <Check className="h-4 w-4" />
              )}
              {submitting ? ts('Creating...') : ts('Create namespace')}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

type DisplayNameDialogProps = {
  /** The namespace to rename; the dialog is open while it is set. */
  namespace: Namespace | null;
  onClose: () => void;
  onSaved: (namespace: Namespace) => void;
};

/** Changes the display name of a namespace; its name stays. */
export function DisplayNameDialog({
  namespace,
  onClose,
  onSaved,
}: DisplayNameDialogProps): React.ReactElement {
  const { ts } = useI18n();
  const client = useClient();
  const remoteNode = useRemoteNode();
  const [displayName, setDisplayName] = React.useState('');
  const [submitting, setSubmitting] = React.useState(false);
  const [error, setError] = React.useState<string | null>(null);
  const hintId = React.useId();

  React.useEffect(() => {
    if (!namespace) return;
    setDisplayName(namespace.displayName);
    setSubmitting(false);
    setError(null);
  }, [namespace]);

  const tooLong = displayNameTooLong(displayName);

  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    if (!namespace || tooLong || submitting) return;
    setSubmitting(true);
    setError(null);
    try {
      const { data, error: apiError } = await client.PATCH(
        '/namespaces/{namespaceName}',
        {
          params: {
            path: { namespaceName: namespace.name },
            query: { remoteNode },
          },
          body: { displayName: displayName.trim() },
        }
      );
      if (apiError || !data) {
        setError(failureText(apiError, ts));
        return;
      }
      onSaved(data);
    } catch (err) {
      setError(failureText(err, ts));
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <Dialog
      open={!!namespace}
      onOpenChange={(next) => !next && !submitting && onClose()}
    >
      <DialogContent className="sm:max-w-md" hideCloseButton={submitting}>
        <DialogHeader>
          <DialogTitle>{ts('Change display name')}</DialogTitle>
          <DialogDescription>
            {ts(
              'Pages show the display name. The name {name}, which links and the CLI use, stays.',
              { name: namespace?.name ?? '' }
            )}
          </DialogDescription>
        </DialogHeader>
        <form onSubmit={submit} className="space-y-4" noValidate>
          <div className="space-y-1.5">
            <Label htmlFor="namespace-new-display-name">
              {ts('Display name')}
            </Label>
            <Input
              id="namespace-new-display-name"
              value={displayName}
              onChange={(e) => setDisplayName(e.target.value)}
              aria-describedby={hintId}
              aria-invalid={tooLong || undefined}
              autoFocus
            />
            <p
              id={hintId}
              className={
                tooLong
                  ? 'text-xs text-destructive'
                  : 'text-xs text-muted-foreground'
              }
            >
              {tooLong
                ? ts('Use at most {count} characters.', {
                    count: MAX_DISPLAY_NAME_LENGTH,
                  })
                : ts('Leave it empty to show the name instead.')}
            </p>
          </div>
          <DialogError message={error} />
          <DialogFooter>
            <Button
              type="button"
              variant="ghost"
              onClick={onClose}
              disabled={submitting}
            >
              <X className="h-4 w-4" />
              {ts('Cancel')}
            </Button>
            <Button
              type="submit"
              variant="primary"
              disabled={submitting || tooLong}
            >
              {submitting ? (
                <Loader2 className="h-4 w-4 animate-spin" />
              ) : (
                <Check className="h-4 w-4" />
              )}
              {submitting ? ts('Saving...') : ts('Save')}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

type DeleteNamespaceDialogProps = {
  /** The namespace to delete; the dialog is open while it is set. */
  namespace: Namespace | null;
  onClose: () => void;
  onDeleted: (namespace: Namespace) => void;
};

/**
 * Deletes a namespace once the admin types its name. A refused delete keeps
 * the dialog open with the server's reason, such as a queued run.
 */
export function DeleteNamespaceDialog({
  namespace,
  onClose,
  onDeleted,
}: DeleteNamespaceDialogProps): React.ReactElement {
  const { ts } = useI18n();
  const client = useClient();
  const remoteNode = useRemoteNode();
  const [typed, setTyped] = React.useState('');
  const [submitting, setSubmitting] = React.useState(false);
  const [error, setError] = React.useState<string | null>(null);
  const confirmId = React.useId();

  React.useEffect(() => {
    if (!namespace) return;
    setTyped('');
    setSubmitting(false);
    setError(null);
  }, [namespace]);

  const confirmed = !!namespace && typed.trim() === namespace.name;

  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    if (!namespace || !confirmed || submitting) return;
    setSubmitting(true);
    setError(null);
    try {
      const { response, error: apiError } = await client.DELETE(
        '/namespaces/{namespaceName}',
        {
          params: {
            path: { namespaceName: namespace.name },
            query: { remoteNode },
          },
          fetch: (request: Request) =>
            fetchWithTimeout(request, undefined, DELETE_TIMEOUT_MS),
        }
      );
      if (apiError || !response.ok) {
        setError(failureText(apiError, ts));
        return;
      }
      onDeleted(namespace);
    } catch (err) {
      setError(failureText(err, ts));
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <Dialog
      open={!!namespace}
      onOpenChange={(next) => !next && !submitting && onClose()}
    >
      <DialogContent className="sm:max-w-lg" hideCloseButton={submitting}>
        <DialogHeader>
          <DialogTitle>{ts('Delete namespace')}</DialogTitle>
          <DialogDescription>
            {ts(
              'Deleting {namespace} removes its DAG directory, its runs, logs, and settings, its role grants, and each API key left with no role. It cannot be undone.',
              { namespace: namespace?.displayName ?? '' }
            )}
          </DialogDescription>
        </DialogHeader>
        <form onSubmit={submit} className="space-y-4" noValidate>
          <div className="space-y-1.5">
            <Label htmlFor={confirmId}>
              {ts('Type {name} to confirm.', { name: namespace?.name ?? '' })}
            </Label>
            <Input
              id={confirmId}
              value={typed}
              onChange={(e) => setTyped(e.target.value)}
              autoComplete="off"
              spellCheck={false}
              className="font-mono"
              autoFocus
            />
          </div>
          {submitting && (
            <p role="status" className="text-xs text-muted-foreground">
              {ts(
                'Waiting for every server, scheduler, and coordinator to let go of the namespace. This can take up to a minute.'
              )}
            </p>
          )}
          <DialogError message={error} />
          <DialogFooter>
            <Button
              type="button"
              variant="ghost"
              onClick={onClose}
              disabled={submitting}
            >
              <X className="h-4 w-4" />
              {ts('Cancel')}
            </Button>
            <Button
              type="submit"
              variant="destructive"
              disabled={!confirmed || submitting}
            >
              {submitting ? (
                <Loader2 className="h-4 w-4 animate-spin" />
              ) : (
                <Trash2 className="h-4 w-4" />
              )}
              {submitting ? ts('Deleting...') : ts('Delete namespace')}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

/** A namespace that unattached state directories record, with their paths. */
export type UnattachedNamespace = { name: string; paths: string[] };

type RestoreNamespaceDialogProps = {
  /** The namespace to restore; the dialog is open while it is set. */
  unattached: UnattachedNamespace | null;
  onClose: () => void;
  onRestored: () => void;
};

/**
 * Registers again the namespace that unattached state directories record. A
 * refused restore keeps the dialog open with the server's reason, such as
 * a namespace that has the name.
 */
export function RestoreNamespaceDialog({
  unattached,
  onClose,
  onRestored,
}: RestoreNamespaceDialogProps): React.ReactElement {
  const { ts } = useI18n();
  const client = useClient();
  const remoteNode = useRemoteNode();
  const [submitting, setSubmitting] = React.useState(false);
  const [error, setError] = React.useState<string | null>(null);

  React.useEffect(() => {
    if (!unattached) return;
    setSubmitting(false);
    setError(null);
  }, [unattached]);

  const restore = async () => {
    if (!unattached || submitting) return;
    setSubmitting(true);
    setError(null);
    try {
      const { response, error: apiError } = await client.POST(
        '/namespaces/unattached/{unattachedNamespaceName}/restore',
        {
          params: {
            path: { unattachedNamespaceName: unattached.name },
            query: { remoteNode },
          },
        }
      );
      if (apiError || !response.ok) {
        setError(failureText(apiError, ts));
        return;
      }
      onRestored();
    } catch (err) {
      setError(failureText(err, ts));
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <Dialog
      open={!!unattached}
      onOpenChange={(next) => !next && !submitting && onClose()}
    >
      <DialogContent className="sm:max-w-lg" hideCloseButton={submitting}>
        <DialogHeader>
          <DialogTitle>{ts('Restore namespace')}</DialogTitle>
          <DialogDescription>
            {ts(
              'Restoring {name} registers it again with the ID that its state directories record, so its runs, settings, and role grants come back. Its display name is its name until you change it.',
              { name: unattached?.name ?? '' }
            )}
          </DialogDescription>
        </DialogHeader>
        <DialogError message={error} />
        <DialogFooter>
          <Button
            type="button"
            variant="ghost"
            onClick={onClose}
            disabled={submitting}
          >
            <X className="h-4 w-4" />
            {ts('Cancel')}
          </Button>
          <Button
            type="button"
            variant="primary"
            onClick={() => void restore()}
            disabled={submitting}
            autoFocus
          >
            {submitting ? (
              <Loader2 className="h-4 w-4 animate-spin" />
            ) : (
              <ArchiveRestore className="h-4 w-4" />
            )}
            {submitting ? ts('Restoring...') : ts('Restore namespace')}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

type DeleteStateDialogProps = {
  /** The namespace whose state to delete; the dialog is open while it is set. */
  unattached: UnattachedNamespace | null;
  onClose: () => void;
  onDeleted: () => void;
};

/**
 * Deletes the unattached state directories of a namespace once the admin
 * types its name. A refused delete keeps the dialog open with the server's
 * reason.
 */
export function DeleteStateDialog({
  unattached,
  onClose,
  onDeleted,
}: DeleteStateDialogProps): React.ReactElement {
  const { ts } = useI18n();
  const client = useClient();
  const remoteNode = useRemoteNode();
  const [typed, setTyped] = React.useState('');
  const [submitting, setSubmitting] = React.useState(false);
  const [error, setError] = React.useState<string | null>(null);
  const confirmId = React.useId();

  React.useEffect(() => {
    if (!unattached) return;
    setTyped('');
    setSubmitting(false);
    setError(null);
  }, [unattached]);

  const confirmed = !!unattached && typed.trim() === unattached.name;

  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    if (!unattached || !confirmed || submitting) return;
    setSubmitting(true);
    setError(null);
    try {
      const { response, error: apiError } = await client.DELETE(
        '/namespaces/unattached/{unattachedNamespaceName}',
        {
          params: {
            path: { unattachedNamespaceName: unattached.name },
            query: { remoteNode },
          },
        }
      );
      if (apiError || !response.ok) {
        setError(failureText(apiError, ts));
        return;
      }
      onDeleted();
    } catch (err) {
      setError(failureText(err, ts));
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <Dialog
      open={!!unattached}
      onOpenChange={(next) => !next && !submitting && onClose()}
    >
      <DialogContent className="sm:max-w-lg" hideCloseButton={submitting}>
        <DialogHeader>
          <DialogTitle>{ts('Delete state directories')}</DialogTitle>
          <DialogDescription>
            {ts(
              'Deleting the state of {name} removes these directories with the runs, logs, and settings in them. It cannot be undone.',
              { name: unattached?.name ?? '' }
            )}
          </DialogDescription>
        </DialogHeader>
        <ul className="space-y-0.5 break-all rounded-md bg-muted/40 p-2 font-mono text-xs">
          {unattached?.paths.map((path) => (
            <li key={path}>{path}</li>
          ))}
        </ul>
        <form onSubmit={submit} className="space-y-4" noValidate>
          <div className="space-y-1.5">
            <Label htmlFor={confirmId}>
              {ts('Type {name} to confirm.', { name: unattached?.name ?? '' })}
            </Label>
            <Input
              id={confirmId}
              value={typed}
              onChange={(e) => setTyped(e.target.value)}
              autoComplete="off"
              spellCheck={false}
              className="font-mono"
              autoFocus
            />
          </div>
          <DialogError message={error} />
          <DialogFooter>
            <Button
              type="button"
              variant="ghost"
              onClick={onClose}
              disabled={submitting}
            >
              <X className="h-4 w-4" />
              {ts('Cancel')}
            </Button>
            <Button
              type="submit"
              variant="destructive"
              disabled={!confirmed || submitting}
            >
              {submitting ? (
                <Loader2 className="h-4 w-4 animate-spin" />
              ) : (
                <Trash2 className="h-4 w-4" />
              )}
              {submitting ? ts('Deleting...') : ts('Delete state')}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
