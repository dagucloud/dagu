// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  renderHook as renderHookOfLibrary,
  type RenderHookOptions,
  type RenderHookResult,
} from '@testing-library/react';
import { useEffect } from 'react';

let commits = 0;

/**
 * Changes the document after each commit of the calling component. waitFor
 * checks again on a change of the document or every 50 ms, so a waitFor on
 * a value that a component keeps outside the document, such as the result
 * of a hook or a location, would wait the whole interval. The change comes
 * from a passive effect, as Testing Library sets result.current in one.
 */
export function useCommitMark(): void {
  useEffect(() => {
    commits++;
    document.body.dataset.testCommits = String(commits);
  });
}

/** renderHook of Testing Library, with {@link useCommitMark}. */
export function renderHook<Result, Props>(
  callback: (props: Props) => Result,
  options?: RenderHookOptions<Props>
): RenderHookResult<Result, Props> {
  return renderHookOfLibrary((props: Props) => {
    const result = callback(props);
    useCommitMark();
    return result;
  }, options);
}
