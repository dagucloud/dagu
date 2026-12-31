// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { Link } from 'react-router-dom';
import {
  AlertTriangle,
  ArchiveRestore,
  FileText,
  FolderX,
  Folders,
  MoreHorizontal,
  Pencil,
  Plus,
  Trash2,
} from 'lucide-react';
import { NamespaceState, type components } from '@/api/v1/schema';
import {
  InlineLoadError,
  LoadErrorState,
  PageLoading,
} from '@/components/PageStates';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu';
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table';
import Title from '@/components/ui/title';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useNamespaces } from '@/contexts/NamespaceContext';
import { useQuery } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import dayjs from '@/lib/dayjs';
import {
  DEFAULT_NAMESPACE_NAME,
  namespacesOf,
  type Namespace,
} from '@/lib/namespace';
import { isNotFoundQueryError } from '@/lib/queryErrors';
import {
  CreateNamespaceDialog,
  DeleteNamespaceDialog,
  DeleteStateDialog,
  DisplayNameDialog,
  RestoreNamespaceDialog,
  type UnattachedNamespace,
} from '@/components/namespace/NamespaceDialogs';

const MIGRATION_REPORT_PATH = '/namespaces/migration-report';

type UnattachedStateDir = components['schemas']['UnattachedStateDir'];

/** Groups unattached state directories by the namespace name they record. */
function unattachedNamespaces(
  dirs: UnattachedStateDir[]
): UnattachedNamespace[] {
  const byName = new Map<string, string[]>();
  for (const dir of dirs) {
    byName.set(dir.name, [...(byName.get(dir.name) ?? []), dir.path]);
  }
  return [...byName]
    .map(([name, paths]) => ({ name, paths }))
    .sort((a, b) => a.name.localeCompare(b.name));
}

/**
 * Lists every namespace for admins, with the namespaces that need their
 * attention, and creates, renames, and deletes namespaces.
 */
export default function NamespacesPage(): React.ReactElement {
  const { t, ts } = useI18n();
  const appBar = React.useContext(AppBarContext);
  const remoteNode = appBar.selectedRemoteNode || 'local';
  const { refresh: refreshSelector } = useNamespaces();
  const [creating, setCreating] = React.useState(false);
  const [renaming, setRenaming] = React.useState<Namespace | null>(null);
  const [deleting, setDeleting] = React.useState<Namespace | null>(null);
  const [restoring, setRestoring] = React.useState<UnattachedNamespace | null>(
    null
  );
  const [deletingState, setDeletingState] =
    React.useState<UnattachedNamespace | null>(null);

  const { setTitle } = appBar;
  React.useEffect(() => {
    setTitle(t('navigation.namespaces'));
  }, [setTitle, t]);

  const list = useQuery('/namespaces', {
    params: { query: { remoteNode } },
  });
  const namespaces = namespacesOf(list.data);
  const unattached = React.useMemo(
    () => unattachedNamespaces(list.data?.unattachedStateDirs ?? []),
    [list.data?.unattachedStateDirs]
  );

  // The list here and the namespace selector both change with each namespace.
  const changed = () => {
    void list.mutate();
    refreshSelector();
  };

  return (
    <div className="flex flex-col gap-4">
      <div className="flex items-center justify-between gap-4">
        <div>
          <Title>{t('navigation.namespaces')}</Title>
          <p className="text-sm text-muted-foreground">
            {ts(
              'Each namespace has its own DAGs, runs, settings, and access. Pages show its display name; links and the CLI use its name.'
            )}
          </p>
        </div>
        {/* The dialog checks a new name against the loaded list. */}
        <Button
          size="sm"
          variant="primary"
          className="h-8"
          disabled={!list.data}
          onClick={() => setCreating(true)}
        >
          <Plus className="h-4 w-4" />
          {ts('New namespace')}
        </Button>
      </div>

      <MigrationReportNotice remoteNode={remoteNode} />
      <PathWarnings warnings={list.data?.warnings ?? []} />
      <UnattachedState
        unattached={unattached}
        onRestore={setRestoring}
        onDelete={setDeletingState}
      />

      {!list.data && list.error && (
        <LoadErrorState
          title={ts("Couldn't load the namespaces")}
          error={list.error}
          onRetry={() => void list.mutate()}
        />
      )}
      {!list.data && !list.error && <PageLoading />}
      {list.data && (
        <div className="card-obsidian overflow-auto">
          <Table className="text-xs">
            <TableHeader>
              <TableRow>
                <TableHead className="w-[240px]">{ts('Namespace')}</TableHead>
                <TableHead className="w-[120px]">{ts('State')}</TableHead>
                <TableHead className="w-[160px]">{ts('Created')}</TableHead>
                <TableHead className="w-[60px]">
                  <span className="sr-only">{ts('Actions')}</span>
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {namespaces.map((namespace) => (
                <NamespaceRow
                  key={namespace.name}
                  namespace={namespace}
                  onRename={() => setRenaming(namespace)}
                  onDelete={() => setDeleting(namespace)}
                />
              ))}
            </TableBody>
          </Table>
        </div>
      )}

      <CreateNamespaceDialog
        open={creating}
        namespaces={namespaces}
        onClose={() => setCreating(false)}
        onCreated={() => {
          setCreating(false);
          changed();
        }}
      />
      <DisplayNameDialog
        namespace={renaming}
        onClose={() => setRenaming(null)}
        onSaved={() => {
          setRenaming(null);
          changed();
        }}
      />
      <RestoreNamespaceDialog
        unattached={restoring}
        onClose={() => setRestoring(null)}
        onRestored={() => {
          setRestoring(null);
          changed();
        }}
      />
      <DeleteStateDialog
        unattached={deletingState}
        onClose={() => setDeletingState(null)}
        onDeleted={() => {
          setDeletingState(null);
          void list.mutate();
        }}
      />
      <DeleteNamespaceDialog
        namespace={deleting}
        onClose={() => {
          setDeleting(null);
          // A delete that failed while removing files leaves the namespace
          // marked deleting, which the list and the selector then show.
          changed();
        }}
        onDeleted={() => {
          setDeleting(null);
          changed();
        }}
      />
    </div>
  );
}

function NamespaceRow({
  namespace,
  onRename,
  onDelete,
}: {
  namespace: Namespace;
  onRename: () => void;
  onDelete: () => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const isDefault = namespace.name === DEFAULT_NAMESPACE_NAME;
  const deleting = namespace.state === NamespaceState.deleting;
  return (
    <TableRow>
      <TableCell className="whitespace-normal">
        <div className="flex items-center gap-2">
          <Folders className="h-3.5 w-3.5 shrink-0 text-muted-foreground" />
          <span className="font-medium text-foreground break-words">
            {namespace.displayName}
          </span>
        </div>
        {namespace.displayName !== namespace.name && (
          <div className="ml-5.5 font-mono text-muted-foreground">
            {namespace.name}
          </div>
        )}
        <StateNote state={namespace.state} />
        {namespace.inPlaceFiles && namespace.inPlaceFiles.length > 0 && (
          <InPlaceFiles files={namespace.inPlaceFiles} />
        )}
      </TableCell>
      <TableCell>
        <StateBadge state={namespace.state} />
      </TableCell>
      <TableCell className="text-muted-foreground">
        {dayjs(namespace.createdAt).format('MMM D, YYYY HH:mm')}
      </TableCell>
      <TableCell className="text-right">
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button
              variant="ghost"
              size="icon-sm"
              aria-label={ts('Actions for {name}', {
                name: namespace.displayName,
              })}
            >
              <MoreHorizontal className="h-4 w-4" />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            {!deleting && (
              <DropdownMenuItem onClick={onRename}>
                <Pencil className="mr-2 h-4 w-4" />
                {ts('Change display name')}
              </DropdownMenuItem>
            )}
            {isDefault ? (
              <DropdownMenuItem disabled>
                <Trash2 className="mr-2 h-4 w-4" />
                {ts('The default namespace cannot be deleted')}
              </DropdownMenuItem>
            ) : (
              <DropdownMenuItem onClick={onDelete} className="text-destructive">
                <Trash2 className="mr-2 h-4 w-4" />
                {deleting ? ts('Finish delete') : ts('Delete')}
              </DropdownMenuItem>
            )}
          </DropdownMenuContent>
        </DropdownMenu>
      </TableCell>
    </TableRow>
  );
}

function StateBadge({ state }: { state: NamespaceState }): React.ReactElement {
  const { ts } = useI18n();
  switch (state) {
    case NamespaceState.missing:
      return <Badge variant="warning">{ts('Missing')}</Badge>;
    case NamespaceState.deleting:
      return <Badge variant="error">{ts('Deleting')}</Badge>;
    default:
      return <Badge variant="success">{ts('Active')}</Badge>;
  }
}

/** Tells an admin what a state that needs attention means and what to do. */
function StateNote({
  state,
}: {
  state: NamespaceState;
}): React.ReactElement | null {
  const { ts } = useI18n();
  let text: string | null = null;
  if (state === NamespaceState.missing) {
    text = ts(
      'Its DAG directory is gone, so it is not scheduled. Its runs, settings, and access stay until the directory returns or you delete the namespace.'
    );
  } else if (state === NamespaceState.deleting) {
    text = ts(
      'A delete is running, or stopped after it began removing files. Delete the namespace again to finish it.'
    );
  }
  if (!text) return null;
  return <p className="ml-5.5 mt-1 text-muted-foreground">{text}</p>;
}

/**
 * Lists the files that run in place as a namespace's, folded, with what
 * moving one changes.
 */
function InPlaceFiles({ files }: { files: string[] }): React.ReactElement {
  const { ts } = useI18n();
  return (
    <details className="ml-5.5 mt-1 text-muted-foreground">
      <summary className="cursor-pointer select-none hover:text-foreground">
        {ts('Files that run in place: {count}', { count: files.length })}
      </summary>
      <p className="mt-1">
        {ts(
          'These DAG files lie outside the namespace’s DAG directory and run where they are. A DAG that sets no working_dir runs in the folder of its file, so moving one into the DAG directory changes where it runs.'
        )}
      </p>
      <ul className="mt-1 space-y-0.5 font-mono break-all">
        {files.map((file) => (
          <li key={file}>{file}</li>
        ))}
      </ul>
    </details>
  );
}

/** Shows the warnings about the paths that namespaces use. */
function PathWarnings({
  warnings,
}: {
  warnings: string[];
}): React.ReactElement | null {
  const { ts } = useI18n();
  if (warnings.length === 0) return null;
  return (
    <section
      aria-labelledby="namespace-path-warnings"
      className="rounded-md border border-warning/30 bg-warning/10 p-3"
    >
      <div className="flex min-w-0 items-start gap-2">
        <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0 text-warning" />
        <div className="min-w-0">
          <h2
            id="namespace-path-warnings"
            className="text-sm font-medium text-foreground"
          >
            {ts('Path settings to check')}
          </h2>
          <ul className="mt-1 list-disc space-y-1 pl-4 text-sm text-muted-foreground">
            {warnings.map((warning) => (
              <li key={warning} className="break-words">
                {warning}
              </li>
            ))}
          </ul>
        </div>
      </div>
    </section>
  );
}

/**
 * Lists the namespaces that state directories record but the registry lacks,
 * each to restore or to delete.
 */
function UnattachedState({
  unattached,
  onRestore,
  onDelete,
}: {
  unattached: UnattachedNamespace[];
  onRestore: (unattached: UnattachedNamespace) => void;
  onDelete: (unattached: UnattachedNamespace) => void;
}): React.ReactElement | null {
  const { ts } = useI18n();
  if (unattached.length === 0) return null;
  return (
    <section
      aria-labelledby="unattached-state"
      className="rounded-md border border-warning/30 bg-warning/10 p-3"
    >
      <div className="flex min-w-0 items-start gap-2">
        <FolderX className="mt-0.5 h-4 w-4 shrink-0 text-warning" />
        <div className="min-w-0">
          <h2
            id="unattached-state"
            className="text-sm font-medium text-foreground"
          >
            {ts('State of namespaces that are not registered')}
          </h2>
          <p className="text-sm text-muted-foreground">
            {ts(
              'These state directories hold the runs, logs, and settings of a namespace that the registry no longer has, as after it was restored from an older backup. A namespace of the same name cannot be created until you restore or delete them.'
            )}
          </p>
        </div>
      </div>
      <ul className="mt-2 divide-y divide-warning/20">
        {unattached.map((item) => (
          <li key={item.name} className="flex items-start gap-3 py-2 pl-6">
            <div className="min-w-0 flex-1">
              <div className="font-mono text-sm font-medium text-foreground">
                {item.name}
              </div>
              <ul className="font-mono text-xs text-muted-foreground break-all">
                {item.paths.map((path) => (
                  <li key={path}>{path}</li>
                ))}
              </ul>
            </div>
            <div className="flex shrink-0 gap-2">
              <Button
                size="sm"
                variant="outline"
                className="h-8"
                aria-label={ts('Restore {name}', { name: item.name })}
                onClick={() => onRestore(item)}
              >
                <ArchiveRestore className="h-4 w-4" />
                {ts('Restore')}
              </Button>
              <Button
                size="sm"
                variant="ghost"
                className="h-8 text-destructive"
                aria-label={ts('Delete the state of {name}', {
                  name: item.name,
                })}
                onClick={() => onDelete(item)}
              >
                <Trash2 className="h-4 w-4" />
                {ts('Delete')}
              </Button>
            </div>
          </li>
        ))}
      </ul>
    </section>
  );
}

/**
 * Points to the report of the upgrade to namespaces, when the install has
 * one, with what needs attention in it. A report with no workspace, no
 * move, and nothing to do, as a fresh install records, shows none.
 */
function MigrationReportNotice({
  remoteNode,
}: {
  remoteNode: string;
}): React.ReactElement | null {
  const { t, ts } = useI18n();
  const report = useQuery(
    '/namespaces/migration-report',
    { params: { query: { remoteNode } } },
    { shouldRetryOnError: false }
  );
  if (report.error && isNotFoundQueryError(report.error)) return null;
  if (!report.data && !report.error) return null;

  const attention = report.data?.attention ?? [];
  if (
    report.data &&
    namespacesOf(report.data).length === 0 &&
    report.data.moves.length === 0 &&
    attention.length === 0
  ) {
    return null;
  }
  return (
    <section
      aria-labelledby="migration-report-notice"
      className={
        attention.length > 0
          ? 'rounded-md border border-warning/30 bg-warning/10 p-3'
          : 'rounded-md border border-border bg-card p-3'
      }
    >
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex min-w-0 items-start gap-2">
          <FileText className="mt-0.5 h-4 w-4 shrink-0 text-muted-foreground" />
          <div className="min-w-0">
            <h2
              id="migration-report-notice"
              className="text-sm font-medium text-foreground"
            >
              {t('navigation.migrationReport')}
            </h2>
            {report.data ? (
              <p className="text-sm text-muted-foreground">
                {attention.length > 0
                  ? ts(
                      'Workspaces made into namespaces: {namespaces}. Groups that need your attention: {groups}.',
                      {
                        namespaces: namespacesOf(report.data).length,
                        groups: attention.length,
                      }
                    )
                  : ts(
                      'Workspaces made into namespaces: {namespaces}. Nothing needs your attention.',
                      { namespaces: namespacesOf(report.data).length }
                    )}
              </p>
            ) : (
              <InlineLoadError
                error={report.error}
                onRetry={() => void report.mutate()}
              />
            )}
          </div>
        </div>
        {report.data && (
          <Button asChild size="sm" variant="outline" className="h-8">
            <Link to={MIGRATION_REPORT_PATH}>{ts('Open report')}</Link>
          </Button>
        )}
      </div>
    </section>
  );
}
