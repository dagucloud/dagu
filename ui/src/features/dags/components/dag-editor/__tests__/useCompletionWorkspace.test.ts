// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import type { components } from '@/api/v1/schema';
import { renderHook } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { useCompletionWorkspace } from '../useCompletionWorkspace';

type DAGDetails = components['schemas']['DAGDetails'];

function dagIn(workspace?: string): DAGDetails {
  return {
    labels: workspace ? [`workspace=${workspace}`] : [],
  } as unknown as DAGDetails;
}

describe('useCompletionWorkspace', () => {
  it('follows the built draft and keeps it while a later draft does not build', () => {
    const saved = dagIn('ops');
    const { result, rerender } = renderHook(
      (props: { draft?: DAGDetails; unsaved: boolean }) =>
        useCompletionWorkspace(saved, props.draft, props.unsaved),
      {
        initialProps: { draft: undefined, unsaved: false } as {
          draft?: DAGDetails;
          unsaved: boolean;
        },
      }
    );
    expect(result.current).toBe('ops');

    rerender({ draft: dagIn('dev'), unsaved: true });
    expect(result.current).toBe('dev');

    // The next edit does not build.
    rerender({ draft: undefined, unsaved: true });
    expect(result.current).toBe('dev');

    // A draft without the label reads the global connections.
    rerender({ draft: dagIn(), unsaved: true });
    expect(result.current).toBe('');
  });

  it('waits for the saved DAG', () => {
    const { result } = renderHook(() =>
      useCompletionWorkspace(undefined, undefined, false)
    );
    expect(result.current).toBeNull();
  });
});
