// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { AlertTriangle, ArrowLeft, Lock, RotateCcw, Save } from 'lucide-react';
import React from 'react';
import { Link, useParams } from 'react-router-dom';
import {
  LoadErrorState,
  NotFoundState,
  PageLoading,
} from '@/components/PageStates';
import { Button } from '@/components/ui/button';
import { useErrorModal } from '@/components/ui/error-modal';
import Title from '@/components/ui/title';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useIsAdmin } from '@/contexts/AuthContext';
import { useConfig } from '@/contexts/ConfigContext';
import DAGEditorWithDocs from '@/features/dags/components/dag-editor/DAGEditorWithDocs';
import { DraftRecoveryCard } from '@/features/dags/components/dag-editor/DraftRecoveryCard';
import ExternalChangeDialog from '@/features/dags/components/dag-editor/ExternalChangeDialog';
import { parseValidationMarkers } from '@/features/dags/components/dag-editor/validationMarkers';
import { isSameYaml } from '@/features/visual-editor/doc/format';
import { useDraftRecovery } from '@/features/visual-editor/run/useDraftRecovery';
import { useClient, useQuery } from '@/hooks/api';
import { whenEnabled } from '@/hooks/queryUtils';
import { useContentEditor } from '@/hooks/useContentEditor';
import { useI18n } from '@/i18n/I18nProvider';
import { isNotFoundQueryError } from '@/lib/queryErrors';
import { useHoldUnsavedEdits } from '@/lib/unsavedEdits';
import { LocalOnlyState } from '../LocalOnlyState';
import { UNSCHEDULED_WARNING } from '../messages';
import { LIBRARY_PATH } from '../paths';

/**
 * Shows one library DAG to every user. Admins edit and save it; a save
 * changes it for every namespace.
 */
export default function LibraryDAGPage(): React.ReactElement {
  const { fileName = '' } = useParams();
  // A new DAG starts with fresh edits and a fresh save.
  return <LibraryDAG key={fileName} fileName={fileName} />;
}

function LibraryDAG({ fileName }: { fileName: string }): React.ReactElement {
  const { t, ts } = useI18n();
  const appBar = React.useContext(AppBarContext);
  const remoteNode = appBar.selectedRemoteNode || 'local';
  const local = remoteNode === 'local';
  const client = useClient();
  const { showError } = useErrorModal();
  const isAdmin = useIsAdmin();
  const writeDags = useConfig().permissions.writeDags;

  const { setTitle } = appBar;
  React.useEffect(() => {
    setTitle(t('navigation.library'));
  }, [setTitle, t]);

  const spec = useQuery(
    '/dags/{fileName}/spec',
    whenEnabled(local, {
      params: { path: { fileName }, query: { remoteNode, library: 'true' } },
    }),
    { revalidateOnFocus: true }
  );
  const data = spec.data;
  const editable = isAdmin && writeDags && !!data;
  const editor = useContentEditor({
    key: `${remoteNode}:${fileName}`,
    serverContent: data ? data.spec : null,
    isSame: isSameYaml,
  });
  useHoldUnsavedEdits(editor.hasUnsavedChanges);
  const [saving, setSaving] = React.useState(false);

  // Unsaved edits stay in browser storage and are offered back on the next
  // visit. Their key is apart from that of a namespace's DAG of the same name.
  const { draft, discard: discardDraft } = useDraftRecovery({
    storageKey: `dagu:library-draft:${remoteNode}:${fileName}`,
    serverText: data?.spec,
    currentText: editor.currentValue ?? undefined,
    isDirty: editor.hasUnsavedChanges,
    // Edits that a newer version waits to replace have no known base.
    baseSha256: editor.conflict.hasConflict ? undefined : data?.sha256,
    isSame: isSameYaml,
  });
  // A draft of an older version is restored only when the admin ignores
  // the newer one, which its save would replace.
  const [staleDraftOpen, setStaleDraftOpen] = React.useState(false);
  const restoreDraft = () => {
    if (!draft) return;
    editor.setCurrentValue(draft.text);
    discardDraft();
  };

  // The hash of the newest version read, which a save sends so that the
  // server refuses to overwrite a file that changed in the meantime.
  const baseShaRef = React.useRef<string | undefined>(undefined);
  React.useEffect(() => {
    if (data?.sha256) baseShaRef.current = data.sha256;
  }, [data?.sha256]);

  const { mutate } = spec;
  const save = React.useCallback(async () => {
    const value = editor.currentValue;
    if (
      !editable ||
      saving ||
      value === null ||
      !editor.hasUnsavedChanges ||
      editor.conflict.hasConflict
    ) {
      return;
    }
    const expectedSha256 = baseShaRef.current;
    editor.beginSave(value);
    setSaving(true);
    try {
      const {
        data: result,
        error,
        response,
      } = await client.PUT('/dags/{fileName}/spec', {
        params: {
          path: { fileName },
          query: { remoteNode, library: 'true' },
        },
        body: { spec: value, ...(expectedSha256 ? { expectedSha256 } : {}) },
      });
      if (response.status === 409) {
        editor.cancelSave();
        showError(
          ts('The file changed on disk'),
          ts('A newer version was saved. Review it before you save again.')
        );
        // The newer version comes in as a change made elsewhere.
        void mutate();
        return;
      }
      if (error || !result) {
        editor.cancelSave();
        showError(
          error?.message || ts('Failed to save spec'),
          ts('Please check the YAML syntax and try again.')
        );
        return;
      }
      if (result.errors?.length) {
        editor.cancelSave();
        showError(
          ts('The spec was not saved'),
          undefined,
          ts('Validation errors'),
          result.errors
        );
        return;
      }
      editor.markAsSaved(value);
      baseShaRef.current = result.sha256;
      void mutate();
    } catch {
      editor.cancelSave();
      showError(ts('Failed to save spec'), ts('Please try again.'));
    } finally {
      setSaving(false);
    }
  }, [
    client,
    editable,
    editor,
    fileName,
    mutate,
    remoteNode,
    saving,
    showError,
    ts,
  ]);

  const saveRef = React.useRef(save);
  React.useEffect(() => {
    saveRef.current = save;
  }, [save]);
  React.useEffect(() => {
    if (!editable) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if ((event.ctrlKey || event.metaKey) && event.key === 's') {
        event.preventDefault();
        void saveRef.current();
      }
    };
    document.addEventListener('keydown', onKeyDown);
    return () => document.removeEventListener('keydown', onKeyDown);
  }, [editable]);

  const { markers, unpositioned } = React.useMemo(
    () => parseValidationMarkers(data?.errors ?? []),
    [data?.errors]
  );

  if (local && spec.error && !data && isNotFoundQueryError(spec.error)) {
    return (
      <NotFoundState
        title={ts('Library DAG not found')}
        description={ts('The library has no DAG named {name}.', {
          name: fileName,
        })}
        action={{ to: LIBRARY_PATH, label: ts('Back to library') }}
      />
    );
  }

  let content: React.ReactNode;
  if (!local) {
    content = <LocalOnlyState />;
  } else if (!data && spec.error) {
    content = (
      <LoadErrorState
        title={ts("Couldn't load the library DAG")}
        error={spec.error}
        onRetry={() => void mutate()}
      />
    );
  } else if (!data) {
    content = <PageLoading />;
  } else {
    content = (
      <>
        {!editable && (
          <div
            role="note"
            className="flex items-start gap-2 rounded-md border border-border bg-muted/40 px-3 py-2 text-sm"
          >
            <Lock
              className="mt-0.5 h-4 w-4 shrink-0 text-muted-foreground"
              aria-hidden="true"
            />
            <p>
              {isAdmin
                ? ts('Read-only: this server does not allow changing DAGs.')
                : ts(
                    'Read-only: every namespace shares library DAGs, so only admins change them. To change this DAG for one namespace, create a DAG of the same name in that namespace.'
                  )}
            </p>
          </div>
        )}
        {editor.conflict.hasConflict && (
          <div
            role="alert"
            className="flex flex-wrap items-center gap-2 rounded-md border border-warning/30 bg-warning/10 px-3 py-2 text-sm"
          >
            <AlertTriangle
              className="h-4 w-4 text-warning"
              aria-hidden="true"
            />
            {ts('The DAG file changed on the server while you were editing.')}
            <Button
              variant="outline"
              size="xs"
              onClick={() => editor.resolveConflict('discard')}
            >
              {ts('Load the server version')}
            </Button>
            <Button
              variant="ghost"
              size="xs"
              onClick={() => editor.resolveConflict('ignore')}
            >
              {ts('Keep my edits')}
            </Button>
          </div>
        )}
        {editable && draft && (
          <DraftRecoveryCard
            savedAt={draft.savedAt}
            onRestore={() => {
              if (draft.baseSha256 !== data.sha256) {
                setStaleDraftOpen(true);
              } else {
                restoreDraft();
              }
            }}
            onDiscard={discardDraft}
          />
        )}
        <ExternalChangeDialog
          visible={staleDraftOpen}
          onDiscard={() => {
            setStaleDraftOpen(false);
            discardDraft();
          }}
          onIgnore={() => {
            setStaleDraftOpen(false);
            restoreDraft();
          }}
        />
        {(data.warnings ?? []).map((warning) => (
          <p
            key={warning}
            role="status"
            className="rounded-md border border-warning/30 bg-warning/10 px-3 py-2 text-sm"
          >
            {warning}
          </p>
        ))}
        {unpositioned.map((problem) => (
          <p
            key={problem}
            className="whitespace-pre-wrap break-words rounded-md bg-destructive/10 p-2 font-mono text-xs text-destructive"
          >
            {problem}
          </p>
        ))}
        <DAGEditorWithDocs
          value={editable ? (editor.currentValue ?? data.spec) : data.spec}
          readOnly={!editable}
          onChange={
            editable
              ? (value) => editor.setCurrentValue(value ?? '')
              : undefined
          }
          className="min-h-[420px]"
          modelUri={`inmemory://dagu/library/${fileName}.yaml`}
          markers={markers}
          changeBaseline={
            editable ? (editor.savedContent ?? undefined) : undefined
          }
          headerActions={
            editable ? (
              <>
                <Button
                  variant="outline"
                  title={ts('Revert to last saved version')}
                  disabled={!editor.hasUnsavedChanges || saving}
                  onClick={editor.discardChanges}
                >
                  <RotateCcw className="h-4 w-4" />
                  {ts('Revert')}
                </Button>
                <Button
                  variant="primary"
                  title={ts('Save changes (Ctrl+S / Cmd+S)')}
                  disabled={
                    !editor.hasUnsavedChanges ||
                    saving ||
                    editor.conflict.hasConflict
                  }
                  onClick={() => void save()}
                >
                  <Save className="h-4 w-4" />
                  {ts('Save')}
                </Button>
              </>
            ) : undefined
          }
        />
      </>
    );
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-3">
      <div className="space-y-1">
        <Link
          to={LIBRARY_PATH}
          className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground desktop:hidden"
        >
          <ArrowLeft className="h-3 w-3" />
          {t('navigation.library')}
        </Link>
        <Title className="break-words">{fileName}</Title>
        {data?.dag?.description && (
          <p className="text-sm text-muted-foreground">
            {data.dag.description}
          </p>
        )}
        {(data?.dag?.schedule?.length ?? 0) > 0 && (
          <p className="text-xs text-warning">{ts(UNSCHEDULED_WARNING)}</p>
        )}
        {editable && (
          <p className="text-xs text-muted-foreground">
            {ts('A save changes this DAG for every namespace that calls it.')}
          </p>
        )}
      </div>
      {content}
    </div>
  );
}
