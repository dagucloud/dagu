// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { components } from '@/api/v1/schema';
import { useI18n } from '@/i18n/I18nProvider';

type ExternalJob = components['schemas']['ExternalJob'];

function navigationURL(raw: string | undefined): string | undefined {
  if (!raw || !/^https?:\/\//i.test(raw) || /[\\?#\s]/u.test(raw)) return;
  try {
    const url = new URL(raw);
    if (!url.username && !url.password) return url.href;
  } catch {
    return;
  }
}

export function ExternalJobs({
  jobs = [],
  truncated,
}: {
  jobs?: ExternalJob[];
  truncated?: boolean;
}) {
  const { ts } = useI18n();
  if (!jobs.length && !truncated) return null;
  return (
    <section className="space-y-1" aria-label={ts('External jobs')}>
      <div className="text-xs font-medium text-muted-foreground">
        {ts('External jobs')}
      </div>
      {truncated && (
        <p className="text-xs text-muted-foreground">
          {ts('Some earlier external jobs were omitted.')}
        </p>
      )}
      {jobs.length > 0 && (
        <ul className="divide-y divide-border rounded-md border">
          {jobs.map((job, index) => {
            const href = navigationURL(job.url);
            const label = `${job.provider} / ${job.id}`;
            return (
              <li
                key={JSON.stringify([
                  job.executionId,
                  job.provider,
                  job.id,
                  index,
                ])}
                className="space-y-0.5 px-2 py-1.5 text-xs [overflow-wrap:anywhere]"
              >
                <div className="flex flex-wrap items-baseline justify-between gap-x-2">
                  {href ? (
                    <a
                      className="underline underline-offset-2"
                      href={href}
                      target="_blank"
                      rel="noopener noreferrer"
                    >
                      {label}
                    </a>
                  ) : (
                    <span>{label}</span>
                  )}
                  <span>{job.status}</span>
                </div>
                <div
                  className="text-muted-foreground"
                  title={[job.runAttemptId, job.executionId]
                    .filter(Boolean)
                    .join(' / ')}
                >
                  {ts('Execution {id}', { id: job.executionId.slice(0, 8) })}
                  {job.retryCount > 0 && (
                    <> · {ts('Retry {count}', { count: job.retryCount })}</>
                  )}
                </div>
              </li>
            );
          })}
        </ul>
      )}
    </section>
  );
}
