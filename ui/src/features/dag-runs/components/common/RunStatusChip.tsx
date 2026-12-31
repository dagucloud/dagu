// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { ReactNode } from 'react';
import { Status, type components } from '@/api/v1/schema';
import StatusChip, { type StatusChipProps } from '@/components/ui/status-chip';
import { useListRunDisplay } from '../../hooks/useListRunDisplay';

interface RunStatusChipProps {
  /** The workflow name of the run. */
  name: string;
  dagRunId?: string;
  status?: Status;
  /** What the run waits for, as the list has it. */
  waitingFor?: components['schemas']['StepWait'];
  size?: StatusChipProps['size'];
  /** The status label of the API, as the list has it. */
  children: ReactNode;
}

/**
 * The status chip of a run in a list. A running run that waits names what it
 * waits for, and a running run of a service DAG with no failed step reads
 * "Healthy" (see runDisplayStatus); every other run reads as its API status
 * says.
 */
export function RunStatusChip({
  name,
  dagRunId,
  status,
  waitingFor,
  size,
  children,
}: RunStatusChipProps) {
  const display = useListRunDisplay(name, dagRunId, status, waitingFor);
  return (
    <StatusChip
      status={status}
      healthy={display?.healthy}
      waitingFor={display?.waitingFor}
      size={size}
    >
      {children}
    </StatusChip>
  );
}
