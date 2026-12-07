// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { CircleCheck, ExternalLink, X } from 'lucide-react';
import React, { useId } from 'react';
import { Link } from 'react-router-dom';
import { Button } from '@/components/ui/button';
import CreateDAGButton from '@/features/dags/components/common/CreateDAGButton';
import { useI18n } from '@/i18n/I18nProvider';
import { cn } from '@/lib/utils';
import { connectionsPath } from '@/pages/connections/shared';
import type { GettingStartedStep } from '../hooks/useGettingStarted';

const SCHEDULING_DOCS_URL = 'https://docs.dagu.sh/writing-workflows/scheduling';

const STEP_TITLES: Record<GettingStartedStep['id'], string> = {
  run: 'Run a workflow',
  create: 'Create your own workflow',
  schedule: 'Put a workflow on a schedule',
  alert: 'Get alerted when something fails',
  account: 'Connect an account',
  ai: 'Connect an MCP client',
};

/**
 * What a step is for. A step with several actions has one line per action
 * offered, in the order of its buttons, saying what that action gives.
 */
function stepDetails(step: GettingStartedStep): string[] {
  switch (step.id) {
    case 'run':
      return [
        step.exampleFile
          ? 'The bundled sample simulates a flaky API call: it fails once, then succeeds on its automatic retry.'
          : 'Start a workflow from the Workflows page.',
      ];
    case 'create':
      return ['Define steps in YAML. Each step runs a command.'];
    case 'schedule':
      return [
        'Add a cron schedule, such as schedule: "0 9 * * *", and the scheduler starts the workflow on time.',
      ];
    case 'alert':
      return [
        ...(step.canConnect
          ? [
              'Dagu Cloud: alerts you when a workflow fails or this server goes down. Email is free for one server. Slack, Teams, PagerDuty, and webhooks need a paid plan or a trial.',
            ]
          : []),
        ...(step.canAddChannel
          ? [
              'Notification channel: this server sends failures to Slack, Teams, Telegram, email, or a webhook, without Dagu Cloud.',
            ]
          : []),
      ];
    case 'account':
      return [
        'Sign in to an OAuth account once, and let workflows call its APIs and MCP tools by name.',
      ];
    case 'ai':
      return [
        ...(step.canCreateKey
          ? [
              'Local MCP: clients that can reach this server, such as Claude Code, connect with an API key. Free.',
            ]
          : []),
        ...(step.canUseCloud
          ? [
              'Remote MCP: clients anywhere, such as ChatGPT, connect through Dagu Cloud with no open port. Needs a paid plan or a trial.',
            ]
          : []),
      ];
  }
}

function StepActions({ step }: { step: GettingStartedStep }) {
  const { ts } = useI18n();
  switch (step.id) {
    case 'run':
      return (
        <Button asChild variant="outline">
          <Link to={step.exampleFile ? `/dags/${step.exampleFile}` : '/dags'}>
            {ts(step.exampleFile ? 'Open the sample' : 'Open Workflows')}
          </Link>
        </Button>
      );
    case 'create':
      return <CreateDAGButton />;
    case 'schedule':
      return (
        <Button asChild variant="outline">
          <a href={SCHEDULING_DOCS_URL} target="_blank" rel="noreferrer">
            {ts('Scheduling guide')}
            <ExternalLink aria-hidden="true" />
          </a>
        </Button>
      );
    case 'alert':
      return (
        <>
          {step.canConnect && (
            <Button asChild variant="outline">
              <Link to="/settings#monitoring">
                {ts('Connect to Dagu Cloud')}
              </Link>
            </Button>
          )}
          {step.canAddChannel && (
            <Button asChild variant="outline">
              <Link to="/notification-channels">
                {ts('Add a notification channel')}
              </Link>
            </Button>
          )}
        </>
      );
    case 'account':
      return (
        <Button asChild variant="outline">
          <Link to={connectionsPath(step.workspace)}>
            {ts('Open Connections')}
          </Link>
        </Button>
      );
    case 'ai':
      return (
        <>
          {step.canCreateKey && (
            <Button asChild variant="outline">
              <Link to="/api-keys">{ts('Local MCP with an API key')}</Link>
            </Button>
          )}
          {step.canUseCloud && (
            <Button asChild variant="outline">
              <Link to="/settings#remote-access">
                {ts('Remote MCP through Dagu Cloud')}
              </Link>
            </Button>
          )}
        </>
      );
  }
}

/**
 * Lists a new server's first steps with an action for each step left. Done
 * steps shrink to their title.
 */
export function GettingStartedChecklist({
  steps,
  onDismiss,
}: {
  steps: GettingStartedStep[];
  onDismiss: () => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const headingId = useId();
  const done = steps.filter((step) => step.done).length;

  return (
    <section
      aria-labelledby={headingId}
      className="rounded-lg border border-border bg-card"
    >
      <div className="flex items-center gap-2 border-b border-border px-3 py-2">
        <h2 id={headingId} className="text-sm font-medium text-foreground">
          {ts('Getting started')}
        </h2>
        <span className="text-xs text-muted-foreground tabular-nums">
          {ts('{done} of {total} done', { done, total: steps.length })}
        </span>
        <button
          type="button"
          onClick={onDismiss}
          className="ml-auto rounded p-0.5 text-muted-foreground hover:text-foreground"
          aria-label={ts('Dismiss')}
        >
          <X className="h-4 w-4" />
        </button>
      </div>
      <ol className="divide-y divide-border">
        {steps.map((step, index) => (
          <li key={step.id} className="flex items-start gap-3 px-3 py-2.5">
            {step.done ? (
              <CircleCheck
                className="mt-0.5 h-4 w-4 shrink-0 text-success"
                aria-hidden="true"
              />
            ) : (
              <span
                className="mt-0.5 flex h-4 w-4 shrink-0 items-center justify-center rounded-full border border-border text-[10px] tabular-nums text-muted-foreground"
                aria-hidden="true"
              >
                {index + 1}
              </span>
            )}
            <div className="flex min-w-0 flex-1 flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
              <div className="min-w-0">
                <p
                  className={cn(
                    'text-sm',
                    step.done
                      ? 'text-muted-foreground'
                      : 'font-medium text-foreground'
                  )}
                >
                  {ts(STEP_TITLES[step.id])}
                  {step.done && (
                    <span className="sr-only"> ({ts('Done')})</span>
                  )}
                </p>
                {!step.done &&
                  stepDetails(step).map((line) => (
                    <p key={line} className="text-xs text-muted-foreground">
                      {ts(line)}
                    </p>
                  ))}
              </div>
              {!step.done && (
                <div className="flex flex-wrap items-center gap-2">
                  <StepActions step={step} />
                </div>
              )}
            </div>
          </li>
        ))}
      </ol>
    </section>
  );
}
