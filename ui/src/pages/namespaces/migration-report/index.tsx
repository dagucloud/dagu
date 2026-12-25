// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { Link } from 'react-router-dom';
import { ArrowLeft, ArrowRight, CheckCircle2 } from 'lucide-react';
import type { components } from '@/api/v1/schema';
import {
  LoadErrorState,
  NotFoundState,
  PageLoading,
} from '@/components/PageStates';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { CopyButton } from '@/components/ui/copy-button';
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
import { useQuery } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { namespacesOf } from '@/lib/namespace';
import { isNotFoundQueryError } from '@/lib/queryErrors';

type Report = components['schemas']['MigrationReport'];
type ReportNamespace = components['schemas']['MigrationReportNamespace'];
type AttentionGroup = components['schemas']['MigrationAttentionGroup'];

const NAMESPACES_PATH = '/namespaces';
// A group shows this many items until the admin asks for all of them, so a
// report with hundreds of items stays readable.
const PREVIEW_ITEMS = 10;

function groupAnchor(group: AttentionGroup): string {
  return `attention-${group.kind}`;
}

/**
 * The report of the upgrade of the install to namespaces: what moved, then
 * each group of items that needs an admin's attention, with what to do.
 */
export default function MigrationReportPage(): React.ReactElement {
  const { t, ts } = useI18n();
  const appBar = React.useContext(AppBarContext);
  const remoteNode = appBar.selectedRemoteNode || 'local';
  const { setTitle } = appBar;
  React.useEffect(() => {
    setTitle(t('navigation.migrationReport'));
  }, [setTitle, t]);

  const report = useQuery(
    '/namespaces/migration-report',
    { params: { query: { remoteNode } } },
    { shouldRetryOnError: false }
  );

  if (report.error && isNotFoundQueryError(report.error)) {
    return (
      <NotFoundState
        title={ts('No migration report')}
        description={ts(
          'This install has no report of an upgrade to namespaces. An install that started with namespaces has none, and neither has one that a release without the report upgraded.'
        )}
        action={{ to: NAMESPACES_PATH, label: ts('Back to namespaces') }}
      />
    );
  }

  return (
    <div className="flex flex-col gap-6 pb-6">
      <div className="space-y-1">
        <Link
          to={NAMESPACES_PATH}
          className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
        >
          <ArrowLeft className="h-3 w-3" />
          {t('navigation.namespaces')}
        </Link>
        <Title>{t('navigation.migrationReport')}</Title>
        <p className="text-sm text-muted-foreground">
          {ts(
            'The first start with namespaces recorded this report before it moved anything. It lists what moved and what needs your attention.'
          )}
        </p>
      </div>

      {report.data ? (
        <ReportView report={report.data} />
      ) : report.error ? (
        <LoadErrorState
          title={ts("Couldn't load the migration report")}
          error={report.error}
          onRetry={() => void report.mutate()}
        />
      ) : (
        <PageLoading />
      )}
    </div>
  );
}

function ReportView({ report }: { report: Report }): React.ReactElement {
  const { ts } = useI18n();
  return (
    <>
      <AttentionSummary groups={report.attention} />

      <section aria-labelledby="report-moved" className="space-y-4">
        <h2 id="report-moved" className="text-lg font-semibold">
          {ts('What moved')}
        </h2>
        <NamespacesMade namespaces={namespacesOf(report)} />
        <StateMoves moves={report.moves} />
      </section>

      {report.attention.length > 0 && (
        <section aria-labelledby="report-attention" className="space-y-3">
          <h2 id="report-attention" className="text-lg font-semibold">
            {ts('Needs attention')}
          </h2>
          {report.attention.map((group) => (
            <AttentionGroupView key={group.kind} group={group} />
          ))}
        </section>
      )}
    </>
  );
}

/** Says at a glance whether anything needs attention, and links each group. */
function AttentionSummary({
  groups,
}: {
  groups: AttentionGroup[];
}): React.ReactElement {
  const { ts } = useI18n();
  if (groups.length === 0) {
    return (
      <div className="flex items-center gap-2 rounded-md border border-border bg-card p-3 text-sm">
        <CheckCircle2 className="h-4 w-4 shrink-0 text-success" />
        {ts('Nothing needs your attention.')}
      </div>
    );
  }
  return (
    <nav
      aria-label={ts('Groups that need attention')}
      className="rounded-md border border-warning/30 bg-warning/10 p-3"
    >
      <p className="mb-2 text-sm font-medium text-foreground">
        {ts('Groups that need your attention: {count}', {
          count: groups.length,
        })}
      </p>
      <ul className="flex flex-wrap gap-2">
        {groups.map((group) => (
          <li key={group.kind}>
            <a
              href={`#${groupAnchor(group)}`}
              className="inline-flex items-center gap-1.5 rounded-md border border-border bg-card px-2 py-1 text-xs text-foreground hover:bg-muted"
            >
              {group.title} <Badge size="sm">{group.items.length}</Badge>
            </a>
          </li>
        ))}
      </ul>
    </nav>
  );
}

function NamespacesMade({
  namespaces,
}: {
  namespaces: ReportNamespace[];
}): React.ReactElement {
  const { ts } = useI18n();
  return (
    <div className="space-y-2">
      <h3 className="text-sm font-medium">
        {ts('Namespaces made from workspaces: {count}', {
          count: namespaces.length,
        })}
      </h3>
      {namespaces.length === 0 ? (
        <p className="text-sm text-muted-foreground">
          {ts(
            'The install had no workspaces. Its DAGs stay in the default namespace.'
          )}
        </p>
      ) : (
        <div className="card-obsidian overflow-auto">
          <Table className="text-xs">
            <TableHeader>
              <TableRow>
                <TableHead className="w-[220px]">{ts('Namespace')}</TableHead>
                <TableHead className="w-[120px]">
                  {ts('Files that run in place')}
                </TableHead>
                <TableHead className="w-[180px]">
                  {ts('Settings from the workspace')}
                </TableHead>
                <TableHead>{ts('Base config, in the order read')}</TableHead>
                <TableHead>{ts('State directory')}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {namespaces.map((namespace) => (
                <TableRow key={namespace.name} className="align-top">
                  <TableCell className="whitespace-normal">
                    <div className="font-mono font-medium text-foreground">
                      {namespace.name}
                    </div>
                    {namespace.displayName !== namespace.name && (
                      <div className="text-muted-foreground">
                        {ts('From workspace {workspace}', {
                          workspace: namespace.displayName,
                        })}
                      </div>
                    )}
                  </TableCell>
                  <TableCell>{namespace.files.length}</TableCell>
                  <TableCell className="whitespace-normal">
                    <OwnSettings namespace={namespace} />
                  </TableCell>
                  <TableCell className="whitespace-normal">
                    <BaseConfigCell namespace={namespace} />
                  </TableCell>
                  <TableCell className="whitespace-normal">
                    <NamespacePaths namespace={namespace} />
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
    </div>
  );
}

/** The workspace's own settings that moved into the namespace, by kind. */
function OwnSettings({
  namespace,
}: {
  namespace: ReportNamespace;
}): React.ReactElement {
  const { ts } = useI18n();
  const settings: [number, string][] = [
    [namespace.secrets, ts('Secrets: {count}', { count: namespace.secrets })],
    [
      namespace.profileDefaults,
      ts('Profile defaults: {count}', { count: namespace.profileDefaults }),
    ],
    [
      namespace.notificationRoutes,
      ts('Notification routes: {count}', {
        count: namespace.notificationRoutes,
      }),
    ],
    [
      namespace.incidentPolicies,
      ts('Incident policies: {count}', { count: namespace.incidentPolicies }),
    ],
    [namespace.views, ts('Saved views: {count}', { count: namespace.views })],
  ];
  const moved = settings.filter(([count]) => count > 0);
  if (moved.length === 0) {
    return <span className="text-muted-foreground">{ts('None')}</span>;
  }
  return (
    <ul className="space-y-0.5">
      {moved.map(([, text]) => (
        <li key={text}>{text}</li>
      ))}
    </ul>
  );
}

function BaseConfigCell({
  namespace,
}: {
  namespace: ReportNamespace;
}): React.ReactElement {
  const { ts } = useI18n();
  return (
    <div className="space-y-1">
      {namespace.baseConfig.length === 0 ? (
        <span className="text-muted-foreground">{ts('None')}</span>
      ) : (
        <ol className="list-decimal space-y-0.5 pl-4 font-mono break-all">
          {namespace.baseConfig.map((file) => (
            <li key={file}>{file}</li>
          ))}
        </ol>
      )}
      {namespace.baseConfigV2Order && (
        <p className="text-muted-foreground">
          {ts(
            'Read in v2’s order until the namespace has a base.yaml of its own.'
          )}
        </p>
      )}
    </div>
  );
}

/** The state directory, and each directory a path in config.yaml sets apart. */
function NamespacePaths({
  namespace,
}: {
  namespace: ReportNamespace;
}): React.ReactElement {
  const { ts } = useI18n();
  const apart = [
    { label: ts('Runs'), path: namespace.runsDir },
    { label: ts('Logs'), path: namespace.logDir },
    { label: ts('Artifacts'), path: namespace.artifactDir },
    { label: ts('Run work directories'), path: namespace.runWorkDir },
  ].filter(({ path }) => path && !isInside(path, namespace.stateDir));
  return (
    <div className="space-y-0.5 font-mono break-all">
      <div>{namespace.stateDir}</div>
      {apart.map(({ label, path }) => (
        <div key={label} className="text-muted-foreground">
          <span className="font-sans">{label}: </span>
          {path}
        </div>
      ))}
    </div>
  );
}

function isInside(path: string, dir: string): boolean {
  const normal = (value: string) =>
    value.replace(/\\/g, '/').replace(/\/+$/, '');
  const root = normal(dir);
  const target = normal(path);
  return root !== '' && (target === root || target.startsWith(`${root}/`));
}

function StateMoves({ moves }: { moves: Report['moves'] }): React.ReactElement {
  const { ts } = useI18n();
  return (
    <div className="space-y-2">
      <h3 className="text-sm font-medium">
        {ts('State that moved into namespaces: {count}', {
          count: moves.length,
        })}
      </h3>
      {moves.length === 0 ? (
        <p className="text-sm text-muted-foreground">
          {ts('No state needed to move.')}
        </p>
      ) : (
        <ul className="card-obsidian divide-y divide-border text-xs">
          {moves.map((move) => (
            <li key={move.from} className="space-y-1 px-3 py-2">
              <div className="flex flex-wrap items-center gap-x-2 gap-y-1 font-mono break-all">
                <span>{move.from}</span>
                <ArrowRight
                  className="h-3 w-3 shrink-0 text-muted-foreground"
                  aria-label={ts('moved to')}
                />
                <span>{move.to}</span>
              </div>
              {move.stays && move.stays.length > 0 && (
                <div className="text-muted-foreground">
                  {ts('Stayed where they were:')}{' '}
                  <span className="font-mono break-all">
                    {move.stays.join(', ')}
                  </span>
                </div>
              )}
              {move.note && (
                <div className="text-muted-foreground">{move.note}</div>
              )}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

function AttentionGroupView({
  group,
}: {
  group: AttentionGroup;
}): React.ReactElement {
  const { ts } = useI18n();
  const [expanded, setExpanded] = React.useState(false);
  const headingId = `${groupAnchor(group)}-title`;
  const hidden = group.items.length - PREVIEW_ITEMS;
  const items = expanded ? group.items : group.items.slice(0, PREVIEW_ITEMS);
  return (
    <section
      id={groupAnchor(group)}
      aria-labelledby={headingId}
      className="card-obsidian scroll-mt-4 space-y-2 p-3"
    >
      <div className="flex items-start justify-between gap-3">
        <h3 className="flex flex-wrap items-center gap-2 text-sm font-semibold">
          <span id={headingId}>{group.title}</span>
          <Badge size="sm">{group.items.length}</Badge>
        </h3>
        <CopyButton
          text={() => group.items.join('\n')}
          label={ts('Copy the items of {title}', { title: group.title })}
        />
      </div>
      <p className="text-sm text-foreground">{group.action}</p>
      <ul
        className={
          expanded
            ? 'max-h-96 space-y-0.5 overflow-auto rounded-md bg-muted p-2 font-mono text-xs'
            : 'space-y-0.5 rounded-md bg-muted p-2 font-mono text-xs'
        }
      >
        {items.map((item, index) => (
          <li key={index} className="whitespace-pre-wrap break-all">
            {item}
          </li>
        ))}
      </ul>
      {hidden > 0 && (
        <Button
          variant="link"
          size="xs"
          className="px-0"
          aria-expanded={expanded}
          onClick={() => setExpanded((value) => !value)}
        >
          {expanded
            ? ts('Show the first {count}', { count: PREVIEW_ITEMS })
            : ts('Show all {count}', { count: group.items.length })}
        </Button>
      )}
    </section>
  );
}
