// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { WorkerHealthStatus } from '@/api/v1/schema';
import { Badge } from '@/components/ui/badge';
import { I18nText } from '@/i18n/I18nText';

/** Names what is wrong with a worker. A healthy worker shows nothing. */
function WorkerHealth({ healthStatus }: { healthStatus: WorkerHealthStatus }) {
  switch (healthStatus) {
    case WorkerHealthStatus.warning:
      return (
        <Badge variant="warning">
          <I18nText text="Late heartbeat" />
        </Badge>
      );
    case WorkerHealthStatus.unhealthy:
      return (
        <Badge variant="error">
          <I18nText text="Not responding" />
        </Badge>
      );
    default:
      return null;
  }
}

export default WorkerHealth;
