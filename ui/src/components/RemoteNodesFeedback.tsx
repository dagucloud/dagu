// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/**
 * Asks remote node users how they use remote nodes, while their future in
 * v3.0 is under review.
 *
 * @module components
 */
import { useI18n } from '@/i18n/I18nProvider';
import { cn } from '@/lib/utils';

const feedbackIssueURL = 'https://github.com/dagucloud/dagu/issues/5108';

export function RemoteNodesFeedback({ className }: { className?: string }) {
  const { ts } = useI18n();
  return (
    <p className={cn('text-muted-foreground', className)}>
      {ts('Remote nodes are under review for v3.0.')}{' '}
      <a
        href={feedbackIssueURL}
        target="_blank"
        rel="noopener noreferrer"
        className="underline hover:no-underline"
      >
        {ts('Tell us how you use them.')}
      </a>
    </p>
  );
}
