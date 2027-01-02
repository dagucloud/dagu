// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Library } from 'lucide-react';
import React from 'react';
import { Link } from 'react-router-dom';
import type { components } from '@/api/v1/schema';
import { PageControls } from '@/components/PageControls';
import {
  EmptyState,
  LoadErrorState,
  PageLoading,
} from '@/components/PageStates';
import { Badge } from '@/components/ui/badge';
import { Input } from '@/components/ui/input';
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
import { DAGPagination } from '@/features/dags/components/common';
import { useQuery } from '@/hooks/api';
import { whenEnabled } from '@/hooks/queryUtils';
import { useDebouncedValue } from '@/hooks/useDebouncedValue';
import { I18nTemplate } from '@/i18n/I18nTemplate';
import { useI18n } from '@/i18n/I18nProvider';
import { isNotFoundQueryError } from '@/lib/queryErrors';
import { LocalOnlyState } from './LocalOnlyState';
import { UNSCHEDULED_WARNING } from './messages';
import { libraryDAGPath } from './paths';

type DAGFile = components['schemas']['DAGFile'];

const PER_PAGE = 100;
const SEARCH_DELAY_MS = 300;

/** Lists the library DAGs, which every namespace can call, to every user. */
export default function LibraryPage(): React.ReactElement {
  const { t, ts } = useI18n();
  const appBar = React.useContext(AppBarContext);
  const remoteNode = appBar.selectedRemoteNode || 'local';
  const local = remoteNode === 'local';
  const [search, setSearch] = React.useState('');
  const name = useDebouncedValue(search.trim(), SEARCH_DELAY_MS);
  const [page, setPage] = React.useState(1);

  const { setTitle } = appBar;
  React.useEffect(() => {
    setTitle(t('navigation.library'));
  }, [setTitle, t]);

  const list = useQuery(
    '/dags',
    whenEnabled(local, {
      params: {
        query: {
          remoteNode,
          library: 'true',
          page,
          perPage: PER_PAGE,
          ...(name ? { name } : {}),
        },
      },
    }),
    // The rows of the last answer stay while the next search loads.
    { keepPreviousData: true }
  );
  const dags = list.data?.dags ?? [];
  const noLibrary = !!list.error && isNotFoundQueryError(list.error);
  const searchable = !!list.data && (dags.length > 0 || name !== '');
  // Files that the library could not read show here, also when no DAG did.
  const listErrors = list.data?.errors?.map((error) => (
    <p
      key={error}
      role="status"
      className="rounded-md border border-warning/30 bg-warning/10 px-3 py-2 text-sm"
    >
      {error}
    </p>
  ));

  let content: React.ReactNode;
  if (!local) {
    content = <LocalOnlyState />;
  } else if (noLibrary) {
    content = (
      <EmptyState
        icon={<Library />}
        title={ts('No library is set up')}
        description={
          <I18nTemplate
            text="An admin sets {setting} to the directory of the library. Its DAGs then show here."
            values={{
              setting: <code className="text-xs">paths.alt_dags_dir</code>,
            }}
          />
        }
      />
    );
  } else if (!list.data && list.error) {
    content = (
      <LoadErrorState
        title={ts("Couldn't load the library")}
        error={list.error}
        onRetry={() => void list.mutate()}
      />
    );
  } else if (!list.data) {
    content = <PageLoading />;
  } else if (dags.length === 0 && name === '') {
    content = (
      <>
        {listErrors}
        <EmptyState
          icon={<Library />}
          title={ts('The library has no DAGs')}
          description={ts(
            'Add DAG files to the directory of the library. Every namespace can then call them.'
          )}
        />
      </>
    );
  } else {
    const totalPages = list.data.pagination?.totalPages ?? 1;
    content = (
      <>
        {listErrors}
        <div className="card-obsidian overflow-auto">
          <Table className="text-xs">
            <TableHeader>
              <TableRow>
                <TableHead className="w-[280px]">{ts('Name')}</TableHead>
                <TableHead>{ts('Description')}</TableHead>
                <TableHead className="w-[240px]">{ts('Labels')}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {dags.length === 0 ? (
                <TableRow>
                  <TableCell
                    colSpan={3}
                    className="whitespace-normal py-6 text-center text-muted-foreground"
                  >
                    {ts('No library DAG matches {name}.', { name })}
                  </TableCell>
                </TableRow>
              ) : (
                dags.map((dag) => <LibraryRow key={dag.fileName} dag={dag} />)
              )}
            </TableBody>
          </Table>
        </div>
        {totalPages > 1 && (
          <div className="flex justify-end">
            <DAGPagination
              totalPages={totalPages}
              page={page}
              pageLimit={PER_PAGE}
              pageChange={setPage}
            />
          </div>
        )}
      </>
    );
  }

  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0 flex-1 basis-64">
          <Title>{t('navigation.library')}</Title>
          <p className="text-sm text-muted-foreground">
            <I18nTemplate
              text="DAGs that every namespace can call with {dagRun}. Each run is recorded in the namespace that starts it. Only admins change them."
              values={{ dagRun: <code className="text-xs">dag.run</code> }}
            />
          </p>
        </div>
        {searchable && (
          <PageControls>
            <Input
              className="h-8 w-[220px]"
              placeholder={ts('Search by name...')}
              aria-label={ts('Search by name...')}
              value={search}
              onChange={(event) => {
                setSearch(event.target.value);
                setPage(1);
              }}
            />
          </PageControls>
        )}
      </div>
      {content}
    </div>
  );
}

function LibraryRow({ dag }: { dag: DAGFile }): React.ReactElement {
  const { ts } = useI18n();
  const labels = dag.dag.labels ?? [];
  return (
    <TableRow>
      <TableCell className="whitespace-normal">
        <Link
          to={libraryDAGPath(dag.fileName)}
          className="break-words font-medium text-primary hover:underline"
        >
          {dag.fileName}
        </Link>
        {dag.errors.map((error) => (
          <p
            key={error}
            className="mt-1 whitespace-pre-wrap break-words font-mono text-destructive"
          >
            {error}
          </p>
        ))}
        {(dag.dag.schedule?.length ?? 0) > 0 && (
          <p className="mt-1 whitespace-normal break-words text-warning">
            {ts(UNSCHEDULED_WARNING)}
          </p>
        )}
      </TableCell>
      <TableCell className="whitespace-normal break-words text-muted-foreground">
        {dag.dag.description}
      </TableCell>
      <TableCell className="whitespace-normal">
        <div className="flex flex-wrap gap-1">
          {labels.map((label) => (
            <Badge key={label} variant="outline" size="sm">
              {label}
            </Badge>
          ))}
        </div>
      </TableCell>
    </TableRow>
  );
}
