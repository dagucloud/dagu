// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Status } from '@/api/v1/schema';
import { isAbortLikeError } from '@/lib/requestTimeout';
import { useDAGRunSSE } from '@/hooks/useDAGRunSSE';
import { useRequestNamespace } from '@/contexts/NamespaceContext';
import { useSubDAGRunSSE } from '@/hooks/useSubDAGRunSSE';
import {
  type DAGRunDetails,
  type DAGRunDetailsRequestTarget,
  fetchDAGRunDetails,
  matchesRequestedDAGRunDetails,
} from './dagRunDetailsRequest';

function toError(
  error: unknown,
  fallbackMessage: string = 'Failed to load DAG run details'
): Error {
  return error instanceof Error ? error : new Error(fallbackMessage);
}

type UseBoundedDAGRunDetailsOptions = {
  target: DAGRunDetailsRequestTarget | null;
  enabled?: boolean;
  pollIntervalMs?: number;
};

type UseBoundedDAGRunDetailsResult = {
  data: DAGRunDetails | null;
  error: Error | null;
  isLoading: boolean;
  isValidating: boolean;
  refresh: (retriedAttemptId?: string) => Promise<void>;
};

function shouldKeepPolling(run: DAGRunDetails | null): boolean {
  if (run?.status == null) {
    return true;
  }
  return [
    Status.NotStarted,
    Status.Queued,
    Status.Running,
    Status.Waiting,
  ].includes(run.status);
}

function shouldUsePollingFallback(sseState: {
  isConnected: boolean;
  isConnecting: boolean;
  shouldUseFallback: boolean;
}): boolean {
  return !(sseState.isConnected && !sseState.shouldUseFallback);
}

export function useBoundedDAGRunDetails({
  target: requested,
  enabled = true,
  pollIntervalMs = 0,
}: UseBoundedDAGRunDetailsOptions): UseBoundedDAGRunDetailsResult {
  const namespace = useRequestNamespace();
  const target = useMemo(
    () => (requested && namespace ? { ...requested, namespace } : requested),
    [namespace, requested]
  );
  const isSubDAGRunTarget = Boolean(
    target?.subDAGRunId && target?.parentName && target?.parentDAGRunId
  );
  const dagRunSSE = useDAGRunSSE(
    target?.name ?? '',
    target?.dagRunId ?? '',
    enabled && target != null && !isSubDAGRunTarget,
    target?.remoteNode
  );
  const subDAGRunSSE = useSubDAGRunSSE(
    target?.parentName ?? '',
    target?.parentDAGRunId ?? '',
    target?.subDAGRunId ?? '',
    enabled && target != null && isSubDAGRunTarget,
    target?.remoteNode
  );
  const sseState = isSubDAGRunTarget ? subDAGRunSSE : dagRunSSE;

  const [data, setData] = useState<DAGRunDetails | null>(null);
  const [error, setError] = useState<Error | null>(null);
  const [isLoading, setIsLoading] = useState(false);
  const [isValidating, setIsValidating] = useState(false);

  const dataRef = useRef<DAGRunDetails | null>(null);
  const targetRef = useRef<DAGRunDetailsRequestTarget | null>(target);
  const enabledRef = useRef(enabled);
  const pollIntervalRef = useRef(pollIntervalMs);
  const usePollingFallbackRef = useRef(shouldUsePollingFallback(sseState));
  const inFlightRef = useRef<Promise<void> | null>(null);
  const pendingRef = useRef(false);
  const retryRef = useRef<{ attemptId: string; until: number } | null>(null);
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const controllerRef = useRef<AbortController | null>(null);
  const mountedRef = useRef(true);

  const requestKey = useMemo(() => {
    if (!target) {
      return null;
    }
    return JSON.stringify(target);
  }, [target]);

  dataRef.current = data;
  targetRef.current = target;
  enabledRef.current = enabled;
  pollIntervalRef.current = pollIntervalMs;
  usePollingFallbackRef.current = shouldUsePollingFallback(sseState);

  const clearPollTimer = useCallback(() => {
    if (timerRef.current) {
      clearTimeout(timerRef.current);
      timerRef.current = null;
    }
  }, []);

  const abortActiveRequest = useCallback(() => {
    if (controllerRef.current) {
      controllerRef.current.abort();
      controllerRef.current = null;
    }
  }, []);

  // The owner may acknowledge scheduling before the new attempt is visible.
  const needsPoll = useCallback(() => {
    const run = dataRef.current;
    const retry = retryRef.current;
    return (
      (retry !== null && retry.attemptId === run?.attemptId) ||
      shouldKeepPolling(run)
    );
  }, []);

  const schedulePoll = useCallback(
    (runFetch: () => Promise<void>) => {
      clearPollTimer();
      if (
        !enabledRef.current ||
        pollIntervalRef.current <= 0 ||
        !usePollingFallbackRef.current ||
        !needsPoll()
      ) {
        return;
      }
      timerRef.current = setTimeout(() => {
        void runFetch();
      }, pollIntervalRef.current);
    },
    [clearPollTimer, needsPoll]
  );

  const runFetch = useCallback(async (): Promise<void> => {
    if (!enabledRef.current || targetRef.current == null) {
      return;
    }

    if (inFlightRef.current) {
      pendingRef.current = true;
      return inFlightRef.current;
    }

    const controller = new AbortController();
    controllerRef.current = controller;

    if (dataRef.current == null) {
      setIsLoading(true);
    } else {
      setIsValidating(true);
    }

    const request = targetRef.current;
    const promise = (async () => {
      let shouldContinue = false;
      let shouldRunPending = false;
      let shouldScheduleNextPoll = false;

      try {
        const next = await fetchDAGRunDetails(request, {
          signal: controller.signal,
        });
        if (controller.signal.aborted || !mountedRef.current) {
          return;
        }
        dataRef.current = next;
        setData(next);
        setError(null);
      } catch (fetchError) {
        if (
          (controller.signal.aborted && isAbortLikeError(fetchError)) ||
          !mountedRef.current
        ) {
          return;
        }
        setError(toError(fetchError));
      } finally {
        if (controllerRef.current === controller) {
          controllerRef.current = null;
        }
        inFlightRef.current = null;
        shouldContinue = mountedRef.current;
        shouldRunPending = pendingRef.current;
        pendingRef.current = false;
        // Check the deadline after a read, not when resuming a hidden tab:
        // the retry may have finished while fallback polling was paused.
        const retry = retryRef.current;
        if (
          retry &&
          (retry.attemptId !== dataRef.current?.attemptId ||
            Date.now() >= retry.until)
        ) {
          retryRef.current = null;
        }
        shouldScheduleNextPoll =
          !shouldRunPending &&
          enabledRef.current &&
          targetRef.current != null &&
          pollIntervalRef.current > 0 &&
          needsPoll();

        if (shouldContinue) {
          setIsLoading(false);
          setIsValidating(false);
        }
      }

      if (!shouldContinue) {
        return;
      }
      if (shouldRunPending) {
        void runFetch();
        return;
      }
      if (shouldScheduleNextPoll) {
        schedulePoll(runFetch);
      }
    })();

    inFlightRef.current = promise;
    return promise;
  }, [needsPoll, schedulePoll]);

  useEffect(() => {
    dataRef.current = null;
    retryRef.current = null;
    setData(null);
    setError(null);
    setIsLoading(false);
    setIsValidating(false);

    if (!enabled || target == null) {
      clearPollTimer();
      abortActiveRequest();
      pendingRef.current = false;
      return;
    }

    clearPollTimer();
    abortActiveRequest();
    pendingRef.current = false;
    void runFetch();

    return () => {
      clearPollTimer();
      abortActiveRequest();
      pendingRef.current = false;
    };
  }, [abortActiveRequest, clearPollTimer, enabled, requestKey, runFetch]);

  useEffect(() => {
    const liveDetails = sseState.data?.dagRunDetails;
    const requestedDagRunID = target?.subDAGRunId ?? target?.dagRunId ?? '';
    if (
      !enabled ||
      liveDetails == null ||
      !matchesRequestedDAGRunDetails(
        liveDetails,
        requestedDagRunID,
        isSubDAGRunTarget ? undefined : target?.name
      )
    ) {
      return;
    }

    clearPollTimer();
    abortActiveRequest();
    pendingRef.current = false;
    dataRef.current = liveDetails;
    if (retryRef.current?.attemptId !== liveDetails.attemptId) {
      retryRef.current = null;
    }
    setData(liveDetails);
    setError(null);
    setIsLoading(false);
    setIsValidating(false);
  }, [abortActiveRequest, clearPollTimer, enabled, requestKey, sseState.data]);

  useEffect(() => {
    if (
      !enabled ||
      target == null ||
      pollIntervalMs <= 0 ||
      !usePollingFallbackRef.current ||
      !needsPoll()
    ) {
      clearPollTimer();
      return;
    }
    if (timerRef.current != null || inFlightRef.current != null) {
      return;
    }
    schedulePoll(runFetch);
  }, [
    clearPollTimer,
    enabled,
    needsPoll,
    pollIntervalMs,
    requestKey,
    runFetch,
    schedulePoll,
    sseState.isConnected,
    sseState.isConnecting,
    sseState.shouldUseFallback,
  ]);

  useEffect(() => {
    return () => {
      mountedRef.current = false;
      clearPollTimer();
      abortActiveRequest();
      pendingRef.current = false;
    };
  }, [abortActiveRequest, clearPollTimer]);

  const refresh = useCallback(
    async (retriedAttemptId?: string): Promise<void> => {
      if (retriedAttemptId && targetRef.current?.subDAGRunId) {
        retryRef.current = {
          attemptId: retriedAttemptId,
          until: Date.now() + 30_000,
        };
      }
      clearPollTimer();
      pendingRef.current = false;
      await runFetch();
    },
    [clearPollTimer, runFetch]
  );

  return {
    data,
    error,
    isLoading,
    isValidating,
    refresh,
  };
}
