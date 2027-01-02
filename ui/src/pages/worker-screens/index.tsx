// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { ArrowLeft, MonitorOff } from 'lucide-react';
import React from 'react';
import { useSearchParams } from 'react-router-dom';
import { WorkerAccessReason } from '@/api/v1/schema';
import { PageControls } from '@/components/PageControls';
import Title from '@/components/ui/title';
import { Button } from '@/components/ui/button';
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from '@/components/ui/empty';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useWorkersList } from '@/features/workers/hooks/useWorkersList';
import { WorkerScreens } from '@/features/workers/screens/WorkerScreens';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';

/** The live screens of this server's workers; ?worker= shows one alone. */
function WorkerScreensPage() {
  const { setTitle } = React.useContext(AppBarContext);
  const { t } = useI18n();
  const [params, setParams] = useSearchParams();
  const selected = params.get('worker');
  const list = useWorkersList('local', true);
  const { workers, isLoading } = list;
  // A server needs no coordinator, so having none leaves the page empty and
  // is no failure. The reason also covers one that this server cannot reach,
  // for which System Status shows what to do.
  const noCoordinator = list.errorReason === WorkerAccessReason.no_coordinator;
  const errors = noCoordinator ? undefined : list.errors;
  const sharing = (workers ?? []).filter((worker) => worker.sharesScreen);
  const shown = selected
    ? sharing.filter((worker) => worker.id === selected)
    : sharing;

  React.useEffect(() => {
    setTitle(t('navigation.screens'));
  }, [setTitle, t]);

  return (
    <div className="flex h-full min-h-0 flex-col gap-3">
      <div className="flex h-8 items-center gap-2 desktop:hidden">
        {selected && (
          <PageControls>
            <Button size="sm" variant="ghost" onClick={() => setParams({})}>
              <ArrowLeft className="h-4 w-4" />
              <I18nText text={'All screens'} />
            </Button>
          </PageControls>
        )}
        <Title className="truncate text-sm">
          {selected ?? <I18nText text={'Worker Screens'} />}
        </Title>
        {!selected && sharing.length > 0 && (
          <span className="text-sm text-muted-foreground">
            {sharing.length}
          </span>
        )}
      </div>
      {errors?.map((error) => (
        <p key={error} className="text-sm text-error">
          {error}
        </p>
      ))}
      {shown.length > 0 ? (
        <WorkerScreens
          key={selected ?? ''}
          workers={shown}
          onSelect={(worker) => setParams(selected ? {} : { worker })}
        />
      ) : (
        !isLoading &&
        !errors && (
          <Empty>
            <EmptyHeader>
              <EmptyMedia>
                <MonitorOff />
              </EmptyMedia>
              <EmptyTitle>
                <I18nText text={'No screens to show'} />
              </EmptyTitle>
              <EmptyDescription>
                <I18nText
                  text={
                    noCoordinator
                      ? 'Screens come from workers, which join through a coordinator. None is running or reachable from this server.'
                      : 'A worker shows its screen here once worker.share_screen is on. The desktop image turns it on.'
                  }
                />
              </EmptyDescription>
            </EmptyHeader>
          </Empty>
        )
      )}
    </div>
  );
}

export default WorkerScreensPage;
