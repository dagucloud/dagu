// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/**
 * StatusUpdateModal component provides a modal dialog for manually updating a step's status.
 *
 * @module features/dags/components/dag-execution
 */
import { Button } from '@/components/ui/button';
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { Spinner } from '@/components/ui/spinner';
import { CheckCircle2, XCircle } from 'lucide-react';
import React from 'react';
import { components, NodeStatus, Status } from '../../../../api/v1/schema';
import { I18nText } from '@/i18n/I18nText';
import { cn } from '@/lib/utils';
import { StepOutputField } from './StepOutputField';
import { type SettableOutput, useSettableOutputs } from './useSettableOutputs';

type Step = components['schemas']['Step'];

/**
 * Props for the StatusUpdateModal component
 */
type Props = {
  /** Whether the modal is visible */
  visible: boolean;
  /** Function to close the modal */
  dismissModal: () => void;
  /** The run that holds the step. While it is running, the step can only succeed. */
  dagRun: components['schemas']['DAGRunDetails'];
  /** Step to update status for */
  step?: Step;
  /** The failure that the step ended with. An update of a running run names it. */
  failureId?: string;
  /** Function called when the user submits the status update */
  onSubmit: (
    step: Step,
    update: components['schemas']['UpdateStepStatusRequest']
  ) => void | Promise<void>;
};

/**
 * StatusUpdateModal allows manually setting a step's status to success or failure
 */
function StatusUpdateModal({ step, ...props }: Props) {
  const { visible, dismissModal, dagRun } = props;
  const successButtonRef = React.useRef<HTMLButtonElement>(null);
  const failedButtonRef = React.useRef<HTMLButtonElement>(null);
  const [opened, setOpened] = React.useState({ visible, count: 0 });
  if (opened.visible !== visible) {
    setOpened({ visible, count: opened.count + (visible ? 1 : 0) });
  }

  // Enter needs no handler: it clicks the focused button.
  const handleKeyDown = (e: React.KeyboardEvent) => {
    // The arrows move the caret of a field.
    if (e.target instanceof HTMLTextAreaElement) return;
    if (e.key === 'ArrowLeft') {
      e.preventDefault();
      successButtonRef.current?.focus();
    } else if (e.key === 'ArrowRight') {
      e.preventDefault();
      failedButtonRef.current?.focus();
    }
  };

  // Don't render if no step is provided
  if (!step) {
    return null;
  }

  return (
    <Dialog open={visible} onOpenChange={(open) => !open && dismissModal()}>
      <DialogContent
        className="max-h-[90dvh] overflow-y-auto sm:max-w-[440px]"
        onKeyDown={handleKeyDown}
      >
        {/* A dialog that opens again while it fades out starts over, and so does
            one behind which the page shows another run. */}
        <StatusUpdateForm
          key={[opened.count, dagRun.name, dagRun.dagRunId, step.name].join(' ')}
          step={step}
          successButtonRef={successButtonRef}
          failedButtonRef={failedButtonRef}
          {...props}
        />
      </DialogContent>
    </Dialog>
  );
}

function StatusUpdateForm({
  visible,
  dagRun,
  step,
  failureId,
  onSubmit,
  successButtonRef,
  failedButtonRef,
}: Props & {
  step: Step;
  successButtonRef: React.RefObject<HTMLButtonElement | null>;
  failedButtonRef: React.RefObject<HTMLButtonElement | null>;
}) {
  const fieldRefs = React.useRef(new Map<string, HTMLTextAreaElement>());
  const [submitting, setSubmitting] = React.useState(false);
  const running = dagRun.status === Status.Running;
  // Refreshing the run must never retarget an open dialog. In a run that has ended,
  // an update replaces any result, also one that the page has not read again yet.
  const [openedFailureId] = React.useState(running ? failureId : undefined);

  const { state, outputs, reload } = useSettableOutputs(dagRun, step);
  const [edits, setEdits] = React.useState<ReadonlyMap<string, string>>(
    new Map()
  );
  const [checked, setChecked] = React.useState(false);
  const valueOf = (output: SettableOutput) =>
    edits.get(output.name) ?? output.value ?? '';
  const isChanged = (output: SettableOutput) =>
    valueOf(output) !== (output.value ?? '');
  const isMissing = (output: SettableOutput) =>
    needsValue(output, valueOf(output));
  const isInvalid = (output: SettableOutput) =>
    output.json && isChanged(output) && !isJSON(valueOf(output));
  const focusField = (output?: SettableOutput) =>
    output && fieldRefs.current.get(output.name)?.focus();

  // The value that a later step needs comes first, unless the user moved on.
  React.useEffect(() => {
    if (document.activeElement === successButtonRef.current) {
      focusField(outputs.find((o) => needsValue(o, o.value ?? '')));
    }
  }, [outputs]);

  const submitStatus = async (status: NodeStatus) => {
    // The buttons still take clicks while the dialog fades out.
    if (submitting || !visible) return;
    const succeeds = status === NodeStatus.Success;
    if (succeeds) {
      if (state === 'loading') return;
      const invalid = outputs.find(isInvalid);
      if (invalid) {
        setChecked(true);
        focusField(invalid);
        return;
      }
    }
    const changed = outputs
      .filter(isChanged)
      .map((output) => [output.name, valueOf(output)]);
    setSubmitting(true);
    try {
      await onSubmit(step, {
        status,
        failureId: openedFailureId,
        ...(succeeds && changed.length > 0
          ? { outputs: Object.fromEntries(changed) }
          : {}),
      });
    } catch {
      // Submit handlers are expected to surface their own user-facing errors.
    } finally {
      setSubmitting(false);
    }
  };

  const confirmField = (output: SettableOutput) => {
    const next = outputs.slice(outputs.indexOf(output) + 1).find(isMissing);
    if (next) {
      focusField(next);
    } else {
      void submitStatus(NodeStatus.Success);
    }
  };

  return (
    <div className="grid gap-4">
      <DialogHeader>
        <DialogTitle className="text-base font-mono">
          <I18nText text={"Update status"} />
        </DialogTitle>
        <p className="text-sm text-muted-foreground font-mono mt-1">
          {step.name}
        </p>
      </DialogHeader>

      {state === 'failed' && (
        <div role="alert" className="flex items-center gap-3 text-sm">
          <span className="flex-1">
            <I18nText text={'The outputs of this step could not be loaded.'} />
          </span>
          <Button
            size="sm"
            variant="outline"
            onClick={() => {
              successButtonRef.current?.focus();
              reload();
            }}
          >
            <I18nText text={'Retry'} />
          </Button>
        </div>
      )}

      {outputs.length > 0 && (
        <fieldset className="space-y-3">
          <legend className="mb-1 text-sm font-medium">
            <I18nText text={'Outputs'} />
          </legend>
          <p className="text-xs text-muted-foreground">
            <I18nText
              text={
                'Success publishes these values. They are stored as plain text.'
              }
            />
          </p>
          {outputs.map((output) => (
            <StepOutputField
              key={output.name}
              ref={(field) => {
                if (field) fieldRefs.current.set(output.name, field);
                else fieldRefs.current.delete(output.name);
              }}
              output={output}
              value={valueOf(output)}
              missing={isMissing(output)}
              invalid={checked && isInvalid(output)}
              onChange={(value) =>
                setEdits((current) =>
                  new Map(current).set(output.name, value)
                )
              }
              onEnter={() => confirmField(output)}
            />
          ))}
        </fieldset>
      )}

      <div className="py-2">
        <div className={cn('grid gap-3', !running && 'grid-cols-2')}>
          <button
            ref={successButtonRef}
            type="button"
            aria-disabled={submitting || state === 'loading'}
            className="group relative overflow-hidden rounded-lg border border-border p-4 transition-colors duration-200 hover:bg-muted focus:border-success focus:bg-success-muted focus:outline-none focus:ring-2 focus:ring-ring aria-disabled:cursor-not-allowed aria-disabled:opacity-50"
            onClick={() => void submitStatus(NodeStatus.Success)}
          >
            <div className="flex flex-col items-center gap-2">
              {state === 'loading' ? (
                <Spinner className="size-8" />
              ) : (
                <CheckCircle2 className="h-8 w-8 text-success" />
              )}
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
    </div>
  );
}

/** Whether something reads the output and would find it empty. */
function needsValue(output: SettableOutput, value: string): boolean {
  const withheld = output.stored && output.value === undefined;
  return (
    value === '' &&
    !withheld &&
    (output.readBy.length > 0 || output.workflowOutput)
  );
}

function isJSON(text: string): boolean {
  try {
    JSON.parse(text);
    return true;
  } catch {
    return false;
  }
}

export default StatusUpdateModal;
