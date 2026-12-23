import { createContext } from 'react';
import type { components } from '@/api/v1/schema';

interface DAGRunContextType {
  refresh: () => void;
  name: string;
  dagRunId: string;
  rootRun?: components['schemas']['DAGRunDetails'];
}

export const DAGRunContext = createContext<DAGRunContextType>({
  refresh: () => {},
  name: '',
  dagRunId: '',
});
