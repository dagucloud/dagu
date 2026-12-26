// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/**
 * StatusUpdateModal component provides a modal dialog for manually updating a step's status.
 *
 * @module features/dags/components/dag-execution
 */
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { CheckCircle2, XCircle } from 'lucide-react';
import React from 'react';
import { components, NodeStatus } from '../../../../api/v1/schema';
import { I18nText } from '@/i18n/I18nText';
import { cn } from '@/lib/utils';

/**
 * Props for the StatusUpdateModal component
 */
type Props = {
  /** Whether the modal is visible */
  visible: boolean;
  /** Function to close the modal */
  dismissModal: () => void;
  /** Step to update status for */
  step?: components['schemas']['Step'];
  /** The failure that the step ended with. An update of a running run names it. */
  failureId?: string;
  /** Whether the run is running, so that the step can only succeed */
  running?: boolean;
  /** Function called when the user submits the status update */
  onSubmit: (
    step: components['schemas']['Step'],
    status: NodeStatus,
    failureId?: string
  ) => void | Promise<void>;
  /** Optional position for the modal (x, y coordinates) */
  position?: { x: number; y: number };
};

/**
 * StatusUpdateModal allows manually setting a step's status to success or failure
 */
function StatusUpdateModal({
  visible,
  dismissModal,
  step,
  failureId,
  running = false,
  onSubmit,
}: Props) {
  const successButtonRef = React.useRef<HTMLButtonElement>(null);
  const failedButtonRef = React.useRef<HTMLButtonElement>(null);
  const [submitting, setSubmitting] = React.useState(false);
  // Refreshing the run must never retarget an open dialog. In a run that has ended,
  // an update replaces any result, also one that the page has not read again yet.
  const target = { visible, failureId: running ? failureId : undefined };
  const [opened, setOpened] = React.useState(target);
  if (opened.visible !== visible) {
    setOpened(target);
  }

  // Don't render if no step is provided
  if (!step) {
    return null;
  }

  const submitStatus = async (status: NodeStatus) => {
    // The buttons still take clicks while the dialog fades out.
    if (submitting || !visible) return;
    setSubmitting(true);
    try {
      await onSubmit(step, status, opened.failureId);
    } catch {
      // Submit handlers are expected to surface their own user-facing errors.
    } finally {
      setSubmitting(false);
    }
  };

  // Enter needs no handler: it clicks the focused button.
  const handleKeyDown = (e: React.KeyboardEvent) => {
    if (e.key === 'ArrowLeft') {
      e.preventDefault();
      successButtonRef.current?.focus();
    } else if (e.key === 'ArrowRight') {
      e.preventDefault();
      failedButtonRef.current?.focus();
    }
  };

  // We're not using the position prop anymore as we want the modal to be centered
  // The Dialog component from shadcn/ui will center the modal by default

  return (
    <Dialog open={visible} onOpenChange={(open) => !open && dismissModal()}>
      <DialogContent className="sm:max-w-[400px]" onKeyDown={handleKeyDown}>
        <DialogHeader>
          <DialogTitle className="text-base font-mono">
            <I18nText text={"Update status"} />
          </DialogTitle>
          <p className="text-sm text-muted-foreground font-mono mt-1">
            {step.name}
          </p>
        </DialogHeader>

        <div className="py-6">
          <div className={cn('grid gap-3', !running && 'grid-cols-2')}>
            <button
              ref={successButtonRef}
              type="button"
              aria-disabled={submitting}
              className="group relative overflow-hidden rounded-lg border border-border p-4 transition-colors duration-200 hover:bg-muted focus:border-success focus:bg-success-muted focus:outline-none focus:ring-2 focus:ring-ring aria-disabled:cursor-not-allowed aria-disabled:opacity-50"
              onClick={() => void submitStatus(NodeStatus.Success)}
            >
              <div className="flex flex-col items-center gap-2">
                <CheckCircle2 className="h-8 w-8 text-success" />
                <span className="font-mono text-sm"><I18nText text={"Success"} /></span>
              </div>
            </button>

            {!running && (
              <button
                ref={failedButtonRef}
                type="button"
                aria-disabled={submitting}
                className="group relative overflow-hidden rounded-lg border border-border p-4 transition-colors duration-200 hover:bg-muted focus:border-error focus:bg-error-muted focus:outline-none focus:ring-2 focus:ring-ring aria-disabled:cursor-not-allowed aria-disabled:opacity-50"
                onClick={() => void submitStatus(NodeStatus.Failed)}
              >
                <div className="flex flex-col items-center gap-2">
                  <XCircle className="h-8 w-8 text-error" />
                  <span className="font-mono text-sm"><I18nText text={"Failed"} /></span>
                </div>
              </button>
            )}
          </div>
          {running && (
            <p className="mt-3 text-xs text-muted-foreground">
              <I18nText
                text={'The steps that this failure blocked run after it.'}
              />
            </p>
          )}
        </div>

        <div className="flex items-center gap-3 text-xs text-muted-foreground font-mono pt-2 border-t border-border">
          {!running && (
            <>
              <span><I18nText text={"←→ Select"} /></span>
              <span className="opacity-40">•</span>
            </>
          )}
          <span><I18nText text={"Enter: Confirm"} /></span>
          <span className="opacity-40">•</span>
          <span><I18nText text={"ESC: Cancel"} /></span>
        </div>
      </DialogContent>
    </Dialog>
  );
}

export default StatusUpdateModal;
