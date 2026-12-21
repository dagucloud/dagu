import { createContext } from 'react';
import { Status } from '@/api/v1/schema';

interface DAGRunContextType {
  refresh: (retriedAttemptId?: string) => void;
  name: string;
  dagRunId: string;
  rootStatus?: Status;
  rootRetryDisabled?: boolean;
  liveParentUnavailable?: boolean;
}

export const DAGRunContext = createContext<DAGRunContextType>({
  refresh: () => {},
  name: '',
  dagRunId: '',
});
