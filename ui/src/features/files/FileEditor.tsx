// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { ArrowUpRight, Lock, Save, Trash2, Undo2 } from 'lucide-react';
import React from 'react';
import { flushSync } from 'react-dom';
import { Link, useHref, useLocation } from 'react-router-dom';
import type { components } from '@/api/v1/schema';
import { PageLoading } from '@/components/PageStates';
import { Button } from '@/components/ui/button';
import { ConfirmDialog } from '@/components/ui/confirm-dialog';
import { useCanWrite } from '@/contexts/AuthContext';
import { useLeaveGuardHost } from '@/contexts/LeaveGuardHostContext';
import { useRequestNamespace } from '@/contexts/NamespaceContext';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { dagPath } from '@/features/calendars/navigation';
import { DraftRecoveryCard } from '@/features/dags/components/dag-editor/DraftRecoveryCard';
import { useDraftRecovery } from '@/features/visual-editor/run/useDraftRecovery';
import { useLeaveGuardLinks } from '@/features/workflow-workspace/settings/useLeaveGuardLinks';
import { useSettingsLeaveGuard } from '@/features/workflow-workspace/settings/useSettingsLeaveGuard';
import { useClient, useQuery } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { formatBytes } from '@/lib/formatBytes';
import { getQueryErrorMessage, isNotFoundQueryError } from '@/lib/queryErrors';
import { ClashDialog, type Clash } from './ClashDialog';

// Monaco is large: a page loads it only when it shows a file.
const FileTextEditor = React.lazy(() => import('./FileTextEditor'));

type FileContent = components['schemas']['FileContentResponse'];

/** Unsaved text, and the version of the file that a save replaces. */
interface Draft {
  text: string;
  /** The hash of that version; absent when the file is gone and a save creates it. */
  base?: string;
}

export interface FileEditorProps {
  /** The file, relative to the DAG directory, with slashes. */
  path: string;
  /** Runs after each save. */
  onSaved?: () => void;
  /** Runs once the file is deleted, here or, as a save finds, elsewhere. */
  onDeleted?: () => void;
  /**
   * Whether a move to a URL of the page keeps the editor, for a page whose
   * address names the open file. Each such move does when absent.
   */
  keeps?: (url: URL) => boolean;
}

/**
 * Edits one file of the DAG directory of the namespace. A save sends the
 * hash of the version it replaces, so it never overwrites a save made
 * since: the editor then shows both versions and the reader keeps one.
 * Unsaved text stays in browser storage and is offered back on the next
 * visit, and the page asks before it is left. Without the right to edit
 * DAGs, or on a server where Git sync only pulls, the file is read-only. A
 * DAG is edited on its own page. The file is on the node of the page.
 */
export function FileEditor(props: FileEditorProps): React.ReactElement {
  const remoteNode = useRemoteNode();
  const namespace = useRequestNamespace();
  // A draft and its hash belong to one file of one namespace on one node.
  return (
    <FileEditorBody
      key={`${remoteNode}\0${namespace}\0${props.path}`}
      remoteNode={remoteNode}
      namespace={namespace}
      {...props}
    />
  );
}

function FileEditorBody({
  path,
  remoteNode,
  namespace,
  onSaved,
  onDeleted,
  keeps,
}: FileEditorProps & {
  remoteNode: string;
  namespace: string;
}): React.ReactElement {
  const { ts } = useI18n();
  const client = useClient();
  const canEdit = useCanWrite();

  const config = useQuery('/sync/config', {
    params: { query: { remoteNode } },
  });
  // The server refuses writes while Git sync only pulls.
  const pullOnly = !!config.data?.enabled && !config.data.pushEnabled;
  // The text of a file needs the right to edit DAGs, as it may hold a password.
  // The editor shows a failed read itself.
  const query = useQuery(
    '/files/content',
    canEdit ? { params: { query: { remoteNode, path } } } : null,
    { onError: () => undefined }
  );
  const file = query.data;

  const [draft, setDraftState] = React.useState<Draft | null>(null);
  // A save reads the newest draft, also one typed while an earlier save ran.
  const draftRef = React.useRef(draft);
  const setDraft = React.useCallback((next: Draft | null) => {
    draftRef.current = next;
    setDraftState(next);
  }, []);
  const [busy, setBusy] = React.useState(false);
  const [clash, setClash] = React.useState<Clash | null>(null);
  const [failure, setFailure] = React.useState<string | null>(null);
  const [confirmingDelete, setConfirmingDelete] = React.useState(false);
  const [gone, setGone] = React.useState(false);
  const saveButton = React.useRef<HTMLButtonElement>(null);

  const text = file?.content;
  // A draft outlives a version that is not text, so that it can be saved.
  const shown = draft?.text ?? text;
  const dirty = draft !== null;
  const writable = canEdit && !pullOnly && !file?.dag && !gone;
  const editable = writable && shown !== undefined;

  const stored = useDraftRecovery({
    storageKey: `dagu:file-draft:${remoteNode}:${namespace}/${path}`,
    serverText: text,
    currentText: shown,
    isDirty: dirty,
    baseSha256: draft ? draft.base : file?.hash,
  });

  const { setDirty, markSaved, guard, confirmDialog, atRisk } =
    useSettingsLeaveGuard();
  React.useLayoutEffect(() => {
    setDirty('page', dirty);
    return () => setDirty('page', false);
  }, [dirty, setDirty]);
  // A confirmed question takes the draft for lost. When the move that it
  // allowed keeps the editor, or is called off, the draft is at risk again.
  React.useLayoutEffect(() => {
    if (dirty && !atRisk) setDirty('page', true);
  }, [dirty, atRisk, setDirty]);
  const register = useLeaveGuardHost()?.register;
  React.useEffect(() => register?.(guard), [register, guard]);
  const baseHref = useHref(useLocation().pathname).replace(/\/+$/, '');
  useLeaveGuardLinks({ dirty, baseHref, guard, keeps });

  React.useEffect(() => {
    // Capture before Monaco. The button owns all the save preconditions.
    const onKeyDown = (event: KeyboardEvent) => {
      const button = saveButton.current;
      if (
        !button ||
        event.defaultPrevented ||
        event.isComposing ||
        event.ctrlKey === event.metaKey ||
        event.altKey ||
        event.shiftKey ||
        event.key.toLowerCase() !== 's'
      ) {
        return;
      }
      // A page may keep the editor mounted but hidden, as behind a diff.
      if (button.closest('[aria-hidden="true"], [inert], [hidden]')) return;
      event.preventDefault();
      if (!event.repeat) button.click();
    };
    document.addEventListener('keydown', onKeyDown, true);
    return () => document.removeEventListener('keydown', onKeyDown, true);
  }, []);

  const params = { query: { remoteNode, path } };

  // Reads the version that stands in the way of a write of the draft.
  const findClash = async () => {
    const { data, error, response } = await client.GET('/files/content', {
      params,
    });
    if (response.status === 404) {
      setClash({ kind: 'deleted' });
    } else if (data) {
      await query.mutate(data, { revalidate: false });
      setClash({ kind: 'changed', hash: data.hash, theirs: data.content });
    } else {
      setFailure(
        getQueryErrorMessage(error, ts('The file could not be read.'))
      );
    }
  };

  const save = async () => {
    const current = draftRef.current;
    if (!current || !editable || busy || clash) return;
    setBusy(true);
    setFailure(null);
    try {
      const { data, error, response } = await client.PUT('/files/content', {
        params,
        body: {
          content: current.text,
          ...(current.base ? { hash: current.base } : {}),
        },
      });
      if (response.status === 409) {
        await findClash();
        return;
      }
      if (!data) {
        setFailure(getQueryErrorMessage(error, ts('The file was not saved.')));
        return;
      }
      await query.mutate(
        {
          ...file,
          content: current.text,
          hash: data.hash,
          size: new TextEncoder().encode(current.text).length,
        },
        { revalidate: false }
      );
      // Text typed while the save ran stays unsaved, on the saved version.
      const latest = draftRef.current;
      if (latest && latest.text !== current.text) {
        setDraft({ text: latest.text, base: data.hash });
      } else {
        // Rendered at once, so that a key that closes the file never finds
        // the saved text still unsaved.
        flushSync(() => {
          setDraft(null);
          markSaved();
        });
      }
      onSaved?.();
    } catch (error) {
      setFailure(getQueryErrorMessage(error, ts('The file was not saved.')));
    } finally {
      setBusy(false);
    }
  };

  const remove = async () => {
    if (!file) return;
    setBusy(true);
    setFailure(null);
    try {
      // The version that the reader saw: the one that a draft was typed on.
      const seen = draftRef.current ? draftRef.current.base : file.hash;
      const { error, response } = await client.DELETE('/files/content', {
        params: { query: { ...params.query, hash: seen } },
      });
      if (response.status === 409) {
        setFailure(
          ts(
            'Someone saved {path} after you opened it, so it was not deleted. Its new version shows now.',
            { path }
          )
        );
        // A draft stays, beside the version that stood in the way.
        if (draftRef.current) await findClash();
        else await query.mutate();
        return;
      }
      // A file that is already gone is deleted as asked.
      if (!response.ok && response.status !== 404) {
        setFailure(
          getQueryErrorMessage(error, ts('The file was not deleted.'))
        );
        return;
      }
      stored.discard();
      setDraft(null);
      setGone(true);
      onDeleted?.();
    } catch (error) {
      setFailure(getQueryErrorMessage(error, ts('The file was not deleted.')));
    } finally {
      setBusy(false);
      setConfirmingDelete(false);
    }
  };

  // The draft, with what was typed while the refused save ran, now
  // replaces the version that the dialog showed.
  const keepMine = () => {
    const mine = draftRef.current;
    if (clash && mine) {
      setDraft({
        text: mine.text,
        base: clash.kind === 'changed' ? clash.hash : undefined,
      });
    }
    setClash(null);
  };

  const takeTheirs = () => {
    const deleted = clash?.kind === 'deleted';
    setDraft(null);
    setClash(null);
    stored.discard();
    if (deleted) {
      setGone(true);
      onDeleted?.();
    }
  };

  // A draft of an older version shows beside the newer one first.
  const restore = () => {
    const offered = stored.draft;
    if (!offered || !file || text === undefined) return;
    stored.discard();
    setDraft({ text: offered.text, base: offered.baseSha256 });
    if (offered.baseSha256 !== file.hash) {
      setClash({ kind: 'changed', hash: file.hash, theirs: text });
    }
  };

  const onChange = (value: string) => {
    if (!editable || !file) return;
    const base = draftRef.current ? draftRef.current.base : file.hash;
    // Text back at the version it replaces is no change, unless a save is
    // writing other text over that version.
    setDraft(
      !busy && value === text && base === file.hash
        ? null
        : { text: value, base }
    );
  };

  if (!canEdit) {
    return (
      <Message>
        {ts('Only people who may edit DAGs can open the text of files.')}
      </Message>
    );
  }
  if (gone) {
    return <Message>{ts('{path} was deleted.', { path })}</Message>;
  }
  if (!file) {
    if (!query.error) return <PageLoading />;
    return (
      <Message role="alert">
        {isNotFoundQueryError(query.error)
          ? ts('{path} is not there anymore.', { path })
          : getQueryErrorMessage(
              query.error,
              ts('The file could not be read.')
            )}
      </Message>
    );
  }

  let status: React.ReactNode = formatBytes(file.size);
  if (busy) {
    status = ts('Saving...');
  } else if (draft && !draft.base) {
    status = ts('Deleted on the server. Save creates the file again.');
  } else if (dirty) {
    status = (
      <span className="inline-flex items-center gap-1.5 text-foreground">
        <span className="size-1.5 rounded-full bg-warning" aria-hidden />
        {ts('Unsaved changes')}
      </span>
    );
  } else if (file.dag) {
    status = (
      <>
        {ts(
          'This file is the DAG {name}. Edit it on its page, which checks it.',
          {
            name: file.dag,
          }
        )}{' '}
        <Link
          to={dagPath(file.dag, remoteNode)}
          className="inline-flex items-center gap-0.5 font-medium text-foreground underline-offset-2 hover:underline"
        >
          {ts('Open the DAG')}
          <ArrowUpRight className="size-3" aria-hidden />
        </Link>
      </>
    );
  } else if (pullOnly) {
    status = (
      <span className="inline-flex items-center gap-1.5">
        <Lock className="size-3" aria-hidden />
        {ts('Read-only: publishing is off, so files change only with a pull.')}
      </span>
    );
  }

  return (
    <div className="flex h-full min-h-0 flex-col">
      <div className="flex min-h-9 shrink-0 flex-wrap items-center gap-x-2 gap-y-1 border-b px-3 py-1 text-xs">
        <p role="status" className="min-w-0 flex-1 text-muted-foreground">
          {status}
        </p>
        {editable && dirty && (
          <Button
            size="xs"
            variant="ghost"
            disabled={busy}
            onClick={() => setDraft(null)}
          >
            <Undo2 />
            {ts('Discard')}
          </Button>
        )}
        {editable && (
          <Button
            ref={saveButton}
            size="xs"
            variant="primary"
            aria-keyshortcuts="Meta+S Control+S"
            title={ts('Save changes (Ctrl+S / Cmd+S)')}
            disabled={!dirty || busy || !!clash}
            onClick={() => void save()}
          >
            <Save />
            {ts('Save')}
          </Button>
        )}
        {writable && (
          <Button
            size="xs"
            variant="ghost"
            className="text-destructive hover:text-destructive"
            disabled={busy}
            onClick={() => setConfirmingDelete(true)}
          >
            <Trash2 />
            {ts('Delete')}
          </Button>
        )}
      </div>
      {editable && stored.draft && !dirty && (
        <div className="shrink-0 border-b px-3 py-2">
          <DraftRecoveryCard
            savedAt={stored.draft.savedAt}
            onRestore={restore}
            onDiscard={stored.discard}
          />
        </div>
      )}
      {failure && (
        <p
          role="alert"
          className="shrink-0 border-b border-destructive/30 bg-destructive/10 px-3 py-1.5 text-xs text-destructive"
        >
          {failure}
        </p>
      )}
      <div className="min-h-0 flex-1">
        {shown === undefined ? (
          <Message>
            {ts(
              'The file is over 1 MB or is not text, so it does not open here. Size: {size}.',
              { size: formatBytes(file.size) }
            )}
          </Message>
        ) : (
          <React.Suspense fallback={<PageLoading />}>
            <FileTextEditor
              modelPath={modelPath(namespace, path)}
              value={shown}
              readOnly={!editable}
              label={path}
              onChange={onChange}
            />
          </React.Suspense>
        )}
      </div>
      <ClashDialog
        path={path}
        clash={clash}
        mine={shown ?? ''}
        onKeepMine={keepMine}
        onTakeTheirs={takeTheirs}
        onClose={() => setClash(null)}
      />
      <ConfirmDialog
        title={ts('Delete {path}?', { path })}
        buttonText={ts('Delete')}
        visible={confirmingDelete}
        dismissModal={() => !busy && setConfirmingDelete(false)}
        cancelDisabled={busy}
        submitDisabled={busy}
        onSubmit={() => void remove()}
        initialFocus="cancel"
      >
        {dirty
          ? ts(
              'This deletes the file from the DAG directory, with your unsaved changes.'
            )
          : ts('This deletes the file from the DAG directory.')}
      </ConfirmDialog>
      {confirmDialog}
    </div>
  );
}

/** The URI of the Monaco model of a file, which names its extension. */
function modelPath(namespace: string, path: string): string {
  const segments = path.split('/').map(encodeURIComponent).join('/');
  return `inmemory://dagu/files/${encodeURIComponent(namespace)}/${segments}`;
}

function Message({
  role,
  children,
}: {
  role?: 'alert';
  children: React.ReactNode;
}): React.ReactElement {
  return (
    <p role={role} className="p-4 text-xs text-muted-foreground">
      {children}
    </p>
  );
}
