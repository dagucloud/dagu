// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Ban, X } from 'lucide-react';
import { useEffect, useRef, useState } from 'react';
import { Button } from '@/components/ui/button';
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { useErrorModal } from '@/components/ui/error-modal';
import { useSimpleToast } from '@/components/ui/simple-toast';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { useClient } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';
import { I18nProps } from '@/i18n/I18nProps';

type Props = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  /** The name and the ID of the root run, for a step of a sub-run. */
  dagName: string;
  dagRunId: string;
  /** The sub-run that holds the step, when the step is not in the root run. */
  subDAGRunId?: string;
  stepName: string;
  /** The push-back iteration of the step that the person sees. */
  iteration: number;
  /**
   * Called after the rejection, or once the dialog closes after a failed one:
   * the run may have moved on.
   */
  onSettled: () => void;
};

export function RejectDAGRunDialog({
  open,
  onOpenChange,
  dagName,
  dagRunId,
  subDAGRunId,
  stepName,
  iteration,
  onSettled,
}: Props) {
  const client = useClient();
  const remoteNode = useRemoteNode();
  const { showError } = useErrorModal();
  const { showToast } = useSimpleToast();
  const { ts } = useI18n();
  const [reason, setReason] = useState('');
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);

  // Refreshing the run must never retarget an open dialog.
  const target = { open, stepName, iteration };
  const [opened, setOpened] = useState(target);
  if (opened.open !== open) {
    setOpened(target);
  }

  const mounted = useRef(false);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);

  const close = () => {
    setReason('');
    setError(null);
    onOpenChange(false);
  };

  const cancel = () => {
    if (submitting) return;
    close();
    if (error) onSettled();
  };

  const reject = async () => {
    // The button still takes clicks while the dialog fades out.
    if (submitting || !open) return;
    setSubmitting(true);
    setError(null);
    try {
      const { stepName, iteration } = opened;
      const query = { remoteNode, expectedIteration: iteration };
      const body = { reason: reason || undefined };
      const { error: refusal } = subDAGRunId
        ? await client.POST(
            '/dag-runs/{name}/{dagRunId}/sub-dag-runs/{subDAGRunId}/steps/{stepName}/reject',
            {
              params: {
                path: { name: dagName, dagRunId, subDAGRunId, stepName },
                query,
              },
              body,
            }
          )
        : await client.POST(
            '/dag-runs/{name}/{dagRunId}/steps/{stepName}/reject',
            {
              params: {
                path: { name: dagName, dagRunId, stepName },
                query,
              },
              body,
            }
          );

      if (refusal) throw new Error(refusal.message);
      showToast('DAG run rejected');
      close();
      onSettled();
    } catch (e) {
      const failure = ts('Failed to reject the run');
      const detail = e instanceof Error ? e.message : '';
      if (mounted.current) {
        setError(detail || failure);
      } else {
        // The host takes the dialog away once no step waits for approval.
        showError(failure, detail);
      }
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <Dialog open={open} onOpenChange={(next) => !next && cancel()}>
      <DialogContent className="sm:max-w-[450px]">
        <DialogHeader>
          <DialogTitle><I18nText text={"Reject run"} /></DialogTitle>
        </DialogHeader>
        <div className="py-2 space-y-3">
          <label htmlFor="rejection-reason" className="sr-only">
            <I18nText text={"Rejection reason (optional)"} />
          </label>
          <I18nProps><textarea
            id="rejection-reason"
            className="w-full px-3 py-1 text-sm border border-border rounded bg-background focus:outline-none focus:border-ring resize-none"
            placeholder="Reason (optional)..."
            rows={2}
            value={reason}
            onChange={(event) => setReason(event.target.value)}
          /></I18nProps>
          {error && (
            <div
              role="alert"
              className="text-sm text-error bg-error-muted p-2 rounded"
            >
              {error}
            </div>
          )}
        </div>
        <DialogFooter>
          <Button
            variant="ghost"
            size="sm"
            onClick={cancel}
            disabled={submitting}
          >
            <X className="h-4 w-4" /> <I18nText text={"Cancel"} />
          </Button>
          <Button
            variant="default"
            size="sm"
            onClick={() => void reject()}
            disabled={submitting}
          >
            <Ban className="h-4 w-4" />{' '}
            <I18nText text={submitting ? 'Rejecting...' : 'Reject'} />
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
