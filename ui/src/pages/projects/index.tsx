// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { Link } from 'react-router-dom';
import {
  FileText,
  Folders,
  MoreHorizontal,
  Pencil,
  Plus,
  Trash2,
} from 'lucide-react';
import { ProjectState } from '@/api/v1/schema';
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
import { useProjects } from '@/contexts/ProjectContext';
import { useQuery } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import dayjs from '@/lib/dayjs';
import { DEFAULT_PROJECT_NAME, type Project } from '@/lib/project';
import { isNotFoundQueryError } from '@/lib/queryErrors';
import {
  CreateProjectDialog,
  DeleteProjectDialog,
  DisplayNameDialog,
} from './ProjectDialogs';

const MIGRATION_REPORT_PATH = '/projects/migration-report';

/**
 * Lists every project for admins, with the projects that need their
 * attention, and creates, renames, and deletes projects.
 */
export default function ProjectsPage(): React.ReactElement {
  const { t, ts } = useI18n();
  const appBar = React.useContext(AppBarContext);
  const remoteNode = appBar.selectedRemoteNode || 'local';
  const { refresh: refreshSelector } = useProjects();
  const [creating, setCreating] = React.useState(false);
  const [renaming, setRenaming] = React.useState<Project | null>(null);
  const [deleting, setDeleting] = React.useState<Project | null>(null);

  const { setTitle } = appBar;
  React.useEffect(() => {
    setTitle(t('navigation.projects'));
  }, [setTitle, t]);

  const list = useQuery('/projects', {
    params: { query: { remoteNode } },
  });
  const projects = list.data?.projects ?? [];

  // The list here and the project selector both change with each project.
  const changed = () => {
    void list.mutate();
    refreshSelector();
  };

  return (
    <div className="flex flex-col gap-4">
      <div className="flex items-center justify-between gap-4">
        <div>
          <Title>{t('navigation.projects')}</Title>
          <p className="text-sm text-muted-foreground">
            {ts(
              'Each project has its own DAGs, runs, settings, and access. Pages show its display name; links and the CLI use its name.'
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
          {ts('New project')}
        </Button>
      </div>

      <MigrationReportNotice remoteNode={remoteNode} />

      {!list.data && list.error && (
        <LoadErrorState
          title={ts("Couldn't load the projects")}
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
                <TableHead>{ts('Project')}</TableHead>
                <TableHead className="w-[120px]">{ts('State')}</TableHead>
                <TableHead className="w-[160px]">{ts('Created')}</TableHead>
                <TableHead className="w-[60px]">
                  <span className="sr-only">{ts('Actions')}</span>
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {projects.map((project) => (
                <ProjectRow
                  key={project.name}
                  project={project}
                  onRename={() => setRenaming(project)}
                  onDelete={() => setDeleting(project)}
                />
              ))}
            </TableBody>
          </Table>
        </div>
      )}

      <CreateProjectDialog
        open={creating}
        projects={projects}
        onClose={() => setCreating(false)}
        onCreated={() => {
          setCreating(false);
          changed();
        }}
      />
      <DisplayNameDialog
        project={renaming}
        onClose={() => setRenaming(null)}
        onSaved={() => {
          setRenaming(null);
          changed();
        }}
      />
      <DeleteProjectDialog
        project={deleting}
        onClose={() => {
          setDeleting(null);
          // A delete that failed while removing files leaves the project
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

function ProjectRow({
  project,
  onRename,
  onDelete,
}: {
  project: Project;
  onRename: () => void;
  onDelete: () => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const isDefault = project.name === DEFAULT_PROJECT_NAME;
  const deleting = project.state === ProjectState.deleting;
  return (
    <TableRow>
      <TableCell className="whitespace-normal">
        <div className="flex items-center gap-2">
          <Folders className="h-3.5 w-3.5 shrink-0 text-muted-foreground" />
          <span className="font-medium text-foreground break-words">
            {project.displayName}
          </span>
        </div>
        {project.displayName !== project.name && (
          <div className="ml-5.5 font-mono text-muted-foreground">
            {project.name}
          </div>
        )}
        <StateNote state={project.state} />
      </TableCell>
      <TableCell>
        <StateBadge state={project.state} />
      </TableCell>
      <TableCell className="text-muted-foreground">
        {dayjs(project.createdAt).format('MMM D, YYYY HH:mm')}
      </TableCell>
      <TableCell>
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button
              variant="ghost"
              size="icon-sm"
              aria-label={ts('Actions for {name}', {
                name: project.displayName,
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
                {ts('The default project cannot be deleted')}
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

function StateBadge({ state }: { state: ProjectState }): React.ReactElement {
  const { ts } = useI18n();
  switch (state) {
    case ProjectState.missing:
      return <Badge variant="warning">{ts('Missing')}</Badge>;
    case ProjectState.deleting:
      return <Badge variant="error">{ts('Deleting')}</Badge>;
    default:
      return <Badge variant="success">{ts('Active')}</Badge>;
  }
}

/** Tells an admin what a state that needs attention means and what to do. */
function StateNote({
  state,
}: {
  state: ProjectState;
}): React.ReactElement | null {
  const { ts } = useI18n();
  let text: string | null = null;
  if (state === ProjectState.missing) {
    text = ts(
      'Its DAG directory is gone, so it is not scheduled. Its runs, settings, and access stay until the directory returns or you delete the project.'
    );
  } else if (state === ProjectState.deleting) {
    text = ts(
      'A delete is running, or stopped after it began removing files. Delete the project again to finish it.'
    );
  }
  if (!text) return null;
  return <p className="ml-5.5 mt-1 text-muted-foreground">{text}</p>;
}

/**
 * Points to the report of the upgrade to projects, when the install has
 * one, with what needs attention in it.
 */
function MigrationReportNotice({
  remoteNode,
}: {
  remoteNode: string;
}): React.ReactElement | null {
  const { t, ts } = useI18n();
  const report = useQuery(
    '/projects/migration-report',
    { params: { query: { remoteNode } } },
    { shouldRetryOnError: false }
  );
  if (report.error && isNotFoundQueryError(report.error)) return null;
  if (!report.data && !report.error) return null;

  const attention = report.data?.attention ?? [];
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
                      'Workspaces made into projects: {projects}. Groups that need your attention: {groups}.',
                      {
                        projects: report.data.projects.length,
                        groups: attention.length,
                      }
                    )
                  : ts(
                      'Workspaces made into projects: {projects}. Nothing needs your attention.',
                      { projects: report.data.projects.length }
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
