import React from 'react';
import { components } from '../../../api/v1/schema';

export type AcceptedChildRetry = {
  runId: string;
  attemptId: string;
  rootAttemptId: string;
  parentStep: string;
};

export const FollowChildRetryContext = React.createContext<
  ((retry: AcceptedChildRetry) => void) | null
>(null);

type RootDAGRunContextType = {
  data: components['schemas']['DAGRunDetails'] | undefined;
  setData(dagRunDetails: components['schemas']['DAGRunDetails']): void;
};

export const RootDAGRunContext = React.createContext<RootDAGRunContextType>({
  data: undefined as components['schemas']['DAGRunDetails'] | undefined,
  setData: () => {
    return;
  },
});
