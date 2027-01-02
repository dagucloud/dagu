// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  ArrowLeft,
  Download,
  FilePlus,
  Save,
  Trash2,
  TriangleAlert,
  Undo2,
  Upload,
} from 'lucide-react';
import React from 'react';
import { Link, useHref, useNavigate, useParams } from 'react-router-dom';
import { PageControls } from '@/components/PageControls';
import {
  InlineLoadError,
  LoadErrorState,
  NotFoundState,
  PageLoading,
} from '@/components/PageStates';
import type { components } from '@/api/v1/schema';
import { HeldContent } from '@/components/HeldContent';
import { Button } from '@/components/ui/button';
import { ConfirmDialog } from '@/components/ui/confirm-dialog';
import { CopyButton } from '@/components/ui/copy-button';
import { useErrorModal } from '@/components/ui/error-modal';
import Title from '@/components/ui/title';
import { ToggleButton, ToggleGroup } from '@/components/ui/toggle-group';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useLeaveGuardHost } from '@/contexts/LeaveGuardHostContext';
import { useRequestNamespace } from '@/contexts/NamespaceContext';
import { useLeaveGuardLinks } from '@/features/workflow-workspace/settings/useLeaveGuardLinks';
import { useSettingsLeaveGuard } from '@/features/workflow-workspace/settings/useSettingsLeaveGuard';
import { useClient, useQuery } from '@/hooks/api';
import { useLastReady } from '@/hooks/useLastReady';
import { useI18n } from '@/i18n/I18nProvider';
import { formatBytes } from '@/lib/formatBytes';
import { isNotFoundQueryError } from '@/lib/queryErrors';
import { cn } from '@/lib/utils';
import {
  deleteSkill,
  deleteSkillFile,
  downloadSkills,
  readSkillFile,
  SKILL_FILE,
  SKILL_FILE_MAX_BYTES,
  writeSkill,
  writeSkillFile,
  type SkillIssue,
  type SkillTarget,
  type WriteFailure,
} from '../api';
import { LinkedNamespaceScope } from '../LinkedNamespaceScope';
import { skillPath, skillsPath } from '../paths';
import { RefusedBadge, SkillIssues } from '../SkillIssues';
import { useCanWriteSkills } from '../useCanWriteSkills';
import { FileDialog } from './FileDialog';

// Monaco is large: the list of skills never loads it.
const FileTextEditor = React.lazy(
  () => import('@/features/files/FileTextEditor')
);
const MarkdownPreview = React.lazy(() => import('./MarkdownPreview'));

/** The text of a file and the hash of the skill version that holds it. */
interface Loaded {
  text: string;
  hash: string;
}

/**
 * Unsaved text of one file, with the hash of the version that the edit
 * started from.
 */
interface Draft {
  path: string;
  text: string;
  base: string;
  /** The text of the version that the edit started from. */
  original: string;
}

/** One file as the right side shows it: its text or why it has none. */
interface FileView {
  path: string;
  /** Its entry in the skill; absent for SKILL.md. */
  file?: components['schemas']['SkillFile'];
  text?: string;
  error?: string;
}

/** A dialog that writes over the version shown when it opened. */
interface Pending {
  /** The file; absent for the skill itself or for a new file. */
  path?: string;
  /** The hash of the version shown when the dialog opened. */
  hash: string;
}

/**
 * Shows one skill: SKILL.md, its files and its issues. A user who may write
 * edits a text file, adds, replaces and deletes files, and deletes the skill.
 */
export default function SkillPage(): React.ReactElement {
  const { name = '' } = useParams();
  return (
    <LinkedNamespaceScope>
      <ScopedSkill name={name} />
    </LinkedNamespaceScope>
  );
}

function ScopedSkill({ name }: { name: string }): React.ReactElement {
  const remoteNode =
    React.useContext(AppBarContext).selectedRemoteNode || 'local';
  const namespace = useRequestNamespace();
  // A draft belongs to one skill of one namespace on one node: a draft and
  // its hash never reach the skill of the same name elsewhere.
  return (
    <Skill
      key={`${namespace}\0${remoteNode}\0${name}`}
      name={name}
      namespace={namespace}
    />
  );
}

function Skill({
  name,
  namespace,
}: {
  name: string;
  namespace: string;
}): React.ReactElement {
  const { t, ts } = useI18n();
  const appBar = React.useContext(AppBarContext);
  const remoteNode = appBar.selectedRemoteNode || 'local';
  const client = useClient();
  const navigate = useNavigate();
  const { showError } = useErrorModal();
  const canWrite = useCanWriteSkills();
  const target = React.useMemo<SkillTarget>(
    () => ({ name, remoteNode }),
    [name, remoteNode]
  );

  const { setTitle } = appBar;
  React.useEffect(() => {
    setTitle(t('navigation.skills'));
  }, [setTitle, t]);

  const detail = useQuery('/skills/{name}', {
    params: { path: { name }, query: { remoteNode } },
  });
  const data = detail.data;

  const [open, setOpen] = React.useState(SKILL_FILE);
  const [mode, setMode] = React.useState<'source' | 'preview'>('source');
  const saveButton = React.useRef<HTMLButtonElement>(null);
  const [draft, setDraft] = React.useState<Draft | null>(null);
  // Set when a write met another version: no write until a reload.
  const [conflict, setConflict] = React.useState(false);
  const [failure, setFailure] = React.useState<{
    message: string;
    issues: SkillIssue[];
  } | null>(null);
  const [busy, setBusy] = React.useState(false);
  const [fileDialog, setFileDialog] = React.useState<Pending | null>(null);
  // The file to delete, or the skill when path is absent.
  const [deleting, setDeleting] = React.useState<Pending | null>(null);
  const [reloads, setReloads] = React.useState(0);

  const files = React.useMemo(
    () => (data?.files ?? []).filter((file) => file.path !== SKILL_FILE),
    [data?.files]
  );
  const openFile = files.find((file) => file.path === open);
  const [fileText, primeFileText] = useSkillFileText(
    target,
    openFile?.text ? open : null,
    `${data?.hash ?? ''}:${reloads}`
  );

  // A file that a reload or another writer removed closes.
  React.useEffect(() => {
    if (data && open !== SKILL_FILE && !openFile && !draft && !busy) {
      setOpen(SKILL_FILE);
    }
  }, [data, open, openFile, draft, busy]);

  let loaded: Loaded | null = null;
  if (data && open === SKILL_FILE) {
    loaded = { text: data.content, hash: data.hash };
  } else if (fileText && 'text' in fileText) {
    loaded = fileText;
  }
  // A draft shows only in the file that it was typed in.
  const shownDraft = draft?.path === open ? draft : null;
  // What the right side shows: the open file once it is read, and the file
  // before it until then.
  const current: FileView = {
    path: open,
    file: openFile,
    text: shownDraft?.text ?? loaded?.text,
    error: fileText && 'error' in fileText ? fileText.error : undefined,
  };
  const view = useLastReady(
    current,
    current.text !== undefined ||
      current.error !== undefined ||
      (!!openFile && !openFile.text)
  );
  const markdown =
    view.text !== undefined && /\.(md|markdown|mdown|mkd)$/i.test(view.path);
  const showPreview = markdown && mode === 'preview';
  const dirty = draft !== null;
  // The API refuses a file above the limit; the page says so before a save.
  const draftText = shownDraft?.text;
  const draftTooLarge = React.useMemo(
    () =>
      draftText !== undefined &&
      new TextEncoder().encode(draftText).length > SKILL_FILE_MAX_BYTES,
    [draftText]
  );
  // A file read without the hash of its version cannot be written.
  const editable =
    canWrite && !busy && !conflict && loaded !== null && loaded.hash !== '';
  // Other writes wait until the draft is saved or discarded, so that the
  // draft keeps the version it started from.
  const canChange = canWrite && !busy && !conflict && !dirty && !!data;

  const { setDirty, markSaved, guard, confirmDialog } = useSettingsLeaveGuard();
  // The guard changes with the screen: a click right after a save ends must not
  // ask about the draft that the save removed.
  React.useLayoutEffect(() => {
    setDirty('page', dirty);
    return () => setDirty('page', false);
  }, [dirty, setDirty]);
  const register = useLeaveGuardHost()?.register;
  React.useEffect(() => register?.(guard), [register, guard]);
  const baseHref = useHref(skillPath(name)).replace(/\/+$/, '');
  const listPath = skillsPath(namespace);
  useLeaveGuardLinks({ dirty, baseHref, guard });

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
      if (button.closest('[aria-hidden="true"], [inert]')) return;
      event.preventDefault();
      if (event.repeat) return;
      button.click();
    };
    document.addEventListener('keydown', onKeyDown, true);
    return () => document.removeEventListener('keydown', onKeyDown, true);
  }, []);

  const fail = (outcome: WriteFailure) => {
    if (outcome.kind === 'conflict') {
      setConflict(true);
      return;
    }
    setFailure({
      message: outcome.message,
      issues: outcome.kind === 'invalid' ? outcome.issues : [],
    });
  };

  const save = async () => {
    if (!shownDraft || !editable || draftTooLarge) return;
    const { path, text, base } = shownDraft;
    setBusy(true);
    setFailure(null);
    const fallback = ts('The change was not saved.');
    const outcome =
      path === SKILL_FILE
        ? await writeSkill(client, target, text, { hash: base }, fallback)
        : await writeSkillFile(
            client,
            target,
            path,
            new Blob([text]),
            base,
            fallback
          );
    if (outcome.ok) {
      if (path !== SKILL_FILE) {
        primeFileText(path, `${outcome.result.hash}:${reloads}`, {
          text,
          hash: outcome.result.hash,
        });
      }
      await detail.mutate();
      setDraft(null);
      // A click made while the save ran is waiting on the leave question.
      // Marking the save lets that question close and the move go on.
      markSaved();
    } else {
      fail(outcome);
    }
    setBusy(false);
  };

  // The conflict stays, and nothing is editable, until the current version
  // is read: a draft never starts from the version that conflicted.
  const reload = async () => {
    setBusy(true);
    setFailure(null);
    const fresh = await client
      .GET('/skills/{name}', {
        params: { path: { name }, query: { remoteNode } },
      })
      .catch((error: unknown) => ({
        data: undefined,
        error: { message: error instanceof Error ? error.message : '' },
      }));
    if (!fresh.data) {
      setFailure({
        message: fresh.error?.message || ts("Couldn't load the skill"),
        issues: [],
      });
      setBusy(false);
      return;
    }
    // The open text file is read too before the draft goes; a file that the
    // skill no longer has closes.
    const next = reloads + 1;
    const file = fresh.data.files.find((entry) => entry.path === open);
    if (open !== SKILL_FILE && file?.text) {
      try {
        const value = await readSkillFile(
          client,
          target,
          open,
          new AbortController().signal
        );
        primeFileText(open, `${fresh.data.hash}:${next}`, value);
      } catch (error) {
        setFailure({
          message:
            (error instanceof Error && error.message) ||
            ts('The file could not be read.'),
          issues: [],
        });
        setBusy(false);
        return;
      }
    }
    await detail.mutate(fresh.data, { revalidate: false });
    setDraft(null);
    setConflict(false);
    setReloads(next);
    setBusy(false);
  };

  const openPath = (path: string) => {
    if (path === open) return;
    guard(() => {
      setDraft(null);
      setFailure(null);
      setOpen(path);
    });
  };

  // Nothing is editable until the write, the reread and the switch to the
  // written file are done.
  const writeFile = async (path: string, content: Blob, hash: string) => {
    setBusy(true);
    const outcome = await writeSkillFile(
      client,
      target,
      path,
      content,
      hash,
      ts('The file was not saved.')
    );
    if (outcome.ok) {
      setFileDialog(null);
      setFailure(null);
      setDraft(null);
      await detail.mutate();
      setOpen(path);
    } else if (outcome.kind === 'conflict') {
      setFileDialog(null);
      setConflict(true);
    }
    setBusy(false);
    return outcome;
  };

  const confirmDelete = async () => {
    if (!deleting) return;
    const { path, hash } = deleting;
    setBusy(true);
    setFailure(null);
    if (path === undefined) {
      const outcome = await deleteSkill(
        client,
        target,
        hash,
        ts('The skill was not deleted.')
      );
      setBusy(false);
      setDeleting(null);
      if (outcome.ok) {
        navigate(listPath, { replace: true });
      } else {
        fail(outcome);
      }
      return;
    }
    const outcome = await deleteSkillFile(
      client,
      target,
      path,
      hash,
      ts('The file was not deleted.')
    );
    setDeleting(null);
    if (outcome.ok) {
      if (open === path) setOpen(SKILL_FILE);
      await detail.mutate();
    } else {
      fail(outcome);
    }
    setBusy(false);
  };

  const download = async () => {
    try {
      await downloadSkills(client, remoteNode, [name]);
    } catch (error) {
      showError(
        (error instanceof Error && error.message) || ts('The download failed'),
        undefined,
        ts('The download failed')
      );
    }
  };

  if (!data && detail.error) {
    return isNotFoundQueryError(detail.error) ? (
      <NotFoundState
        title={ts('Skill not found')}
        description={ts('This namespace has no skill named {name}.', { name })}
        action={{ to: listPath, label: ts('Back to skills') }}
      />
    ) : (
      <LoadErrorState
        title={ts("Couldn't load the skill")}
        error={detail.error}
        onRetry={() => void detail.mutate()}
      />
    );
  }
  if (!data) return <PageLoading />;

  const issues = [...data.errors, ...data.warnings];

  let body: React.ReactNode;
  if (view.file && !view.file.text) {
    body = (
      <p className="p-4 text-sm text-muted-foreground">
        {ts('This file is not shown as text. Size: {size}.', {
          size: formatBytes(view.file.size),
        })}
      </p>
    );
  } else if (view.error !== undefined) {
    body = (
      <div className="p-4">
        <InlineLoadError
          error={{ message: view.error }}
          onRetry={() => setReloads((count) => count + 1)}
        />
      </div>
    );
  } else if (view.text === undefined) {
    body = <PageLoading />;
  } else {
    body = (
      <React.Suspense fallback={<PageLoading />}>
        <FileTextEditor
          modelPath={modelPath(namespace, name, view.path)}
          value={view.text}
          readOnly={!editable}
          label={view.path}
          prose
          onChange={(value) => {
            if (!loaded || !editable) return;
            const base = loaded;
            const path = open;
            // A text back at the version that the edit started from is no
            // change, also when a newer version came in meanwhile.
            setDraft((previous) => {
              const current = previous?.path === path ? previous : null;
              if (value === (current?.original ?? base.text)) return null;
              return current
                ? { ...current, text: value }
                : { path, text: value, base: base.hash, original: base.text };
            });
          }}
        />
      </React.Suspense>
    );
  }

  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0 flex-1 basis-64 space-y-1">
          <Link
            to={listPath}
            className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground desktop:hidden"
          >
            <ArrowLeft className="size-3" />
            {ts('Back to skills')}
          </Link>
          <div className="flex flex-wrap items-center gap-2 empty:hidden">
            <Title badge={!data.summary.valid && <RefusedBadge />}>
              {name}
            </Title>
          </div>
          {data.summary.description && (
            <p className="break-words text-sm text-muted-foreground">
              {data.summary.description}
            </p>
          )}
        </div>
        <PageControls className="flex gap-2">
          <Button size="sm" onClick={() => void download()}>
            <Download />
            {ts('Download')}
          </Button>
          {canWrite && (
            <Button
              size="sm"
              variant="destructive"
              disabled={!canChange}
              onClick={() => setDeleting({ hash: data.hash })}
            >
              <Trash2 />
              {ts('Delete skill')}
            </Button>
          )}
        </PageControls>
      </div>

      {!canWrite && (
        <p className="text-xs text-muted-foreground">
          {ts('Read-only: your role cannot change skills.')}
        </p>
      )}

      {conflict && (
        <div
          role="alert"
          className="flex flex-wrap items-center gap-2 rounded-md border border-warning/40 bg-warning/10 px-3 py-2 text-sm"
        >
          <TriangleAlert className="size-4 shrink-0 text-warning" />
          <span className="min-w-0 flex-1">
            {ts(
              'The skill changed on the server after you opened it. Nothing was saved. Reload to see the current version; this discards your change.'
            )}
          </span>
          {draft && (
            <CopyButton
              size="sm"
              text={draft.text}
              label={ts('Copy my change')}
            />
          )}
          <Button size="sm" disabled={busy} onClick={() => void reload()}>
            {ts('Reload')}
          </Button>
        </div>
      )}

      {failure && (
        <div
          role="alert"
          className="space-y-1 rounded-md border border-destructive/30 bg-destructive/5 px-3 py-2"
        >
          <p className="text-sm text-destructive">
            {failure.issues.length > 0
              ? ts('The server refused the change.')
              : failure.message}
          </p>
          <SkillIssues issues={failure.issues} />
        </div>
      )}

      <SkillIssues issues={issues} />

      <div className="grid gap-4 md:grid-cols-[240px_minmax(0,1fr)]">
        <nav aria-label={ts('Files')} className="flex flex-col gap-1">
          {[{ path: SKILL_FILE, size: undefined }, ...files].map((file) => (
            <button
              key={file.path}
              type="button"
              aria-current={file.path === open ? 'page' : undefined}
              onClick={() => openPath(file.path)}
              className={cn(
                'flex items-center justify-between gap-2 rounded-md px-2 py-1 text-left font-mono text-xs hover:bg-muted',
                file.path === open && 'bg-muted font-medium'
              )}
            >
              <span className="min-w-0 break-all">{file.path}</span>
              {file.size !== undefined && (
                <span className="shrink-0 text-muted-foreground">
                  {formatBytes(file.size)}
                </span>
              )}
            </button>
          ))}
          {canWrite && (
            <Button
              size="xs"
              variant="ghost"
              className="justify-start"
              disabled={!canChange}
              onClick={() => setFileDialog({ hash: data.hash })}
            >
              <FilePlus />
              {ts('Add a file')}
            </Button>
          )}
        </nav>

        <HeldContent
          held={view.path !== open}
          className="card-obsidian flex min-w-0 flex-col"
        >
          <div className="flex flex-wrap items-center gap-2 border-b px-3 py-2">
            <span className="min-w-0 basis-full break-all font-mono text-xs sm:flex-[1_1_9rem]">
              {view.path}
            </span>
            {markdown && (
              <ToggleGroup aria-label={view.path}>
                <ToggleButton
                  value="source"
                  groupValue={mode}
                  className="h-6 px-2"
                  onClick={() => setMode('source')}
                >
                  {canWrite ? ts('Edit') : ts('Source')}
                </ToggleButton>
                <ToggleButton
                  value="preview"
                  groupValue={mode}
                  className="h-6 px-2"
                  // The source stays until the preview has loaded.
                  onClick={() =>
                    React.startTransition(() => setMode('preview'))
                  }
                >
                  {ts('Preview')}
                </ToggleButton>
              </ToggleGroup>
            )}
            {draftTooLarge && (
              <span role="alert" className="text-xs text-destructive">
                {ts('A file can hold at most {max}.', {
                  max: formatBytes(SKILL_FILE_MAX_BYTES),
                })}
              </span>
            )}
            {canWrite && (
              <>
                {dirty && (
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
                {(view.path === SKILL_FILE || view.file?.text) && (
                  <Button
                    ref={saveButton}
                    size="xs"
                    variant="primary"
                    aria-keyshortcuts="Meta+S Control+S"
                    title={ts('Save changes (Ctrl+S / Cmd+S)')}
                    disabled={!shownDraft || !editable || draftTooLarge}
                    onClick={() => void save()}
                  >
                    <Save />
                    {ts('Save')}
                  </Button>
                )}
                {view.file && (
                  <div className="flex flex-wrap items-center gap-2">
                    <Button
                      size="xs"
                      disabled={!canChange}
                      onClick={() =>
                        setFileDialog({ path: view.path, hash: data.hash })
                      }
                    >
                      <Upload />
                      {ts('Replace')}
                    </Button>
                    <Button
                      size="xs"
                      variant="ghost"
                      disabled={!canChange}
                      onClick={() =>
                        setDeleting({ path: view.path, hash: data.hash })
                      }
                    >
                      <Trash2 />
                      {ts('Delete file')}
                    </Button>
                  </div>
                )}
              </>
            )}
          </div>
          <div className="h-[60vh] min-h-[320px]">
            {/* Keep the editor mounted so preview preserves selection and undo. */}
            <div hidden={showPreview} className="h-full">
              {body}
            </div>
            {showPreview && (
              <div
                key={view.path}
                className="h-full overflow-auto break-words p-5"
              >
                <MarkdownPreview
                  key={data.hash}
                  content={view.text ?? ''}
                  target={target}
                  current={view.path}
                  files={data.files}
                  onOpen={openPath}
                />
              </div>
            )}
          </div>
        </HeldContent>
      </div>

      {fileDialog && (
        <FileDialog
          path={fileDialog.path}
          existing={new Set(files.map((file) => file.path))}
          onWrite={(path, content) => writeFile(path, content, fileDialog.hash)}
          onClose={() => setFileDialog(null)}
        />
      )}
      <ConfirmDialog
        title={
          deleting?.path === undefined
            ? ts('Delete skill {name}?', { name })
            : ts('Delete {path}?', { path: deleting.path })
        }
        buttonText={ts('Delete')}
        visible={deleting !== null}
        dismissModal={() => !busy && setDeleting(null)}
        cancelDisabled={busy}
        submitDisabled={busy}
        onSubmit={() => void confirmDelete()}
        initialFocus="cancel"
      >
        {deleting?.path === undefined
          ? ts('This deletes the folder of the skill {name} with every file.', {
              name,
            })
          : ts('This deletes {path} from the skill {name}.', {
              path: deleting.path,
              name,
            })}
      </ConfirmDialog>
      {confirmDialog}
    </div>
  );
}

/** The URI of the Monaco model of a file, which names its extension. */
function modelPath(namespace: string, name: string, path: string): string {
  const segments = [namespace, name, ...path.split('/')];
  return `inmemory://dagu/skills/${segments.map(encodeURIComponent).join('/')}`;
}

/**
 * Reads the text of a file of the skill once for each version, and lets a
 * write set the text that it wrote, so the editor does not read it back.
 */
function useSkillFileText(
  target: SkillTarget,
  path: string | null,
  version: string
): [
  Loaded | { error: string } | null,
  (path: string, version: string, value: Loaded) => void,
] {
  const { ts } = useI18n();
  const client = useClient();
  const [state, setState] = React.useState<{
    key: string;
    value: Loaded | { error: string };
  } | null>(null);
  const key = path === null ? '' : `${path}\0${version}`;

  // A text that is cached for this version, read or set by a write, is not
  // read again. The cache holds one text, so another file replaces it.
  const cachedKey = state?.key;

  React.useEffect(() => {
    if (path === null || cachedKey === key) return;
    const controller = new AbortController();
    readSkillFile(client, target, path, controller.signal).then(
      (value) => setState({ key, value }),
      (error: unknown) => {
        if (controller.signal.aborted) return;
        setState({
          key,
          value: {
            error:
              (error instanceof Error && error.message) ||
              ts('The file could not be read.'),
          },
        });
      }
    );
    return () => controller.abort();
  }, [client, target, path, key, cachedKey, ts]);

  const prime = React.useCallback(
    (primedPath: string, primedVersion: string, value: Loaded) =>
      setState({ key: `${primedPath}\0${primedVersion}`, value }),
    []
  );
  return [state?.key === key ? state.value : null, prime];
}
