// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  WorkerConnection,
  WorkerHealthStatus,
  WorkerVersionDrift,
  type components,
} from '@/api/v1/schema';
import { Badge } from '@/components/ui/badge';
import RelativeTime from '@/components/ui/relative-time';
import { I18nText } from '@/i18n/I18nText';
import WorkerHealth from './WorkerHealth';

type Worker = components['schemas']['Worker'];

/**
 * WorkerBadges marks what sets a worker apart from a healthy one on the
 * server's version and TLS, which has no badge.
 */
export function WorkerBadges({ worker }: { worker: Worker }) {
  return (
    <>
      <WorkerHealth healthStatus={worker.healthStatus} />
      {worker.healthStatus !== WorkerHealthStatus.healthy && (
        <RelativeTime
          className="text-xs text-muted-foreground"
          timestamp={worker.lastHeartbeatAt}
          compact
        />
      )}
      {worker.versionDrift === WorkerVersionDrift.behind && (
        <Badge variant="warning">
          <I18nText text="Older version" />
        </Badge>
      )}
      {worker.versionDrift === WorkerVersionDrift.ahead && (
        <Badge>
          <I18nText text="Newer version" />
        </Badge>
      )}
      {worker.defaultNamespaceOnly && (
        <Badge variant="warning">
          <I18nText text="Default namespace only" />
        </Badge>
      )}
      {/* Neutral: plaintext can be on purpose, as behind a service mesh. */}
      {worker.connection === WorkerConnection.plaintext && (
        <Badge>
          <I18nText text="Plaintext" />
        </Badge>
      )}
    </>
  );
}

/** Counts the workers marked as not responding. */
export function countNotResponding(workers: Worker[]): number {
  return workers.filter(
    (worker) => worker.healthStatus === WorkerHealthStatus.unhealthy
  ).length;
}
