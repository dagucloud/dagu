import { Button } from '@/components/ui/button';
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { Check, RotateCcw, X } from 'lucide-react';
import { useEffect, useState } from 'react';
import { components } from '../../../../api/v1/schema';
import PushBackHistory from '../common/PushBackHistory';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nProps } from '@/i18n/I18nProps';
import { I18nText } from '@/i18n/I18nText';

type Step = components['schemas']['Step'];
type PushBackHistoryEntry = components['schemas']['PushBackHistoryEntry'];

type Props = {
  visible: boolean;
  dismissModal: () => void;
  step: Step;
  pushBackHistory?: PushBackHistoryEntry[];
  onApprove?: (inputs: Record<string, string>) => Promise<void>;
  onPushBack?: (inputs: Record<string, string>) => Promise<void>;
};

export function StepReviewModal({
  visible,
  dismissModal,
  step,
  pushBackHistory,
  onApprove,
  onPushBack,
}: Props) {
  const { ts } = useI18n();
  const [inputs, setInputs] = useState<Record<string, string>>({});
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const requiredFields = step.approval?.required || [];
  // The server refuses an approval without its required inputs, so Approve
  // shows the fields when some are required.
  const showInputs = !onApprove || requiredFields.length > 0;
  const inputFields = [
    ...(step.approval?.input || []),
    ...requiredFields.filter(
      (field) => !(step.approval?.input || []).includes(field)
    ),
  ];

  const isValid = requiredFields.every(
    (field) => inputs[field] && inputs[field].trim() !== ''
  );

  useEffect(() => {
    if (visible) {
      setInputs({});
      setError(null);
      setLoading(false);
    }
  }, [visible]);

  const handleAction = async (
    action: (inputs: Record<string, string>) => Promise<void>,
    failure: string
  ) => {
    if (!isValid) {
      setError(ts('Please fill in all required fields'));
      return;
    }
    setLoading(true);
    setError(null);
    try {
      await action(inputs);
      dismissModal();
    } catch (e) {
      const err = e as { message?: string };
      setError(err.message || failure);
    } finally {
      setLoading(false);
    }
  };

  const handleSubmit = () => {
    if (onApprove) {
      handleAction(onApprove, ts('Failed to approve step'));
    } else if (onPushBack) {
      handleAction(onPushBack, ts('Failed to retry step'));
    }
  };

  const handleKeyDown = (e: React.KeyboardEvent) => {
    // Enter also confirms the text of an input method.
    if (
      e.key !== 'Enter' ||
      e.shiftKey ||
      e.nativeEvent.isComposing ||
      e.keyCode === 229 ||
      loading
    )
      return;
    e.preventDefault();
    handleSubmit();
  };

  const title = onApprove ? 'Approve: {step}' : 'Retry: {step}';
  const actionLabel = onApprove ? 'Approve' : 'Retry';
  const loadingLabel = onApprove ? 'Approving...' : 'Retrying...';
  const rewindTo = step.approval?.rewindTo;
  const actionIcon = onApprove ? (
    <Check className="h-4 w-4" />
  ) : (
    <RotateCcw className="h-4 w-4" />
  );
  const actionVariant = onApprove ? ('primary' as const) : ('outline' as const);

  return (
    <Dialog open={visible} onOpenChange={() => !loading && dismissModal()}>
      <DialogContent className="sm:max-w-[450px]">
        <DialogHeader>
          <DialogTitle className="text-base">
            <I18nText text={title} values={{ step: step.name }} />
          </DialogTitle>
          {onPushBack && (
            <DialogDescription>
              {rewindTo && rewindTo !== step.name ? (
                <I18nText
                  text={
                    'Runs {step} and every step that depends on it again, then waits for approval again.'
                  }
                  values={{ step: rewindTo }}
                />
              ) : (
                <I18nText
                  text={'Runs this step again, then waits for approval again.'}
                />
              )}
            </DialogDescription>
          )}
        </DialogHeader>

        <div className="py-2 space-y-3" onKeyDown={handleKeyDown}>
          {onPushBack && pushBackHistory && pushBackHistory.length > 0 && (
            <I18nProps><PushBackHistory
              history={pushBackHistory}
              title="Previous Push-backs"
            /></I18nProps>
          )}

          {inputFields.length > 0 && showInputs && (
            <div className="space-y-3">
              {inputFields.map((field) => {
                const isRequired = requiredFields.includes(field);
                const fieldId = `review-input-${field}`;
                return (
                  <div key={field}>
                    <label
                      htmlFor={fieldId}
                      className="block text-sm font-medium mb-1"
                    >
                      {field}
                      {isRequired && <span className="text-error ml-1">*</span>}
                    </label>
                    <input
                      id={fieldId}
                      type="text"
                      value={inputs[field] || ''}
                      onChange={(e) =>
                        setInputs((prev) => ({
                          ...prev,
                          [field]: e.target.value,
                        }))
                      }
                      className="w-full px-3 py-1 text-sm border border-border rounded bg-background focus:outline-none focus:border-ring"
                      placeholder={ts('Enter {field}', { field })}
                    />
                  </div>
                );
              })}
            </div>
          )}

          {error && (
            <div className="text-sm text-error bg-error-muted p-2 rounded">
              {error}
            </div>
          )}
        </div>

        <DialogFooter>
          <Button
            size="sm"
            variant="ghost"
            onClick={dismissModal}
            disabled={loading}
          >
            <X className="h-4 w-4" />
            <I18nText text={"Cancel"} />
          </Button>
          <Button
            size="sm"
            variant={actionVariant}
            onClick={handleSubmit}
            disabled={loading || (!isValid && requiredFields.length > 0)}
          >
            {actionIcon}
            <I18nText text={loading ? loadingLabel : actionLabel} />
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
