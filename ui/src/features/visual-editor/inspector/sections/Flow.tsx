// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { ReactElement } from 'react';
import type { SectionProps } from '../types';
import { ContinueOn } from './flow/ContinueOn';
import { Dependencies } from './flow/Dependencies';
import { EnvEditor } from './flow/EnvEditor';
import { FailOn } from './flow/FailOn';
import { Outputs } from './flow/Outputs';
import { Preconditions } from './flow/Preconditions';
import { Timing } from './flow/Timing';

/**
 * Flow settings of a step: dependencies (read-only), timeout and retry,
 * `continue_on`, `fail_on`, preconditions, environment and declared outputs.
 * `docText` is the text of the DAG, whose YAML nodes tell what `fail_on` can
 * edit.
 */
export function FlowSection(
  props: SectionProps & { docText?: string }
): ReactElement {
  return (
    <div className="space-y-3">
      <Dependencies {...props} />
      <Timing {...props} />
      <ContinueOn {...props} />
      <FailOn {...props} />
      <Preconditions {...props} />
      <EnvEditor {...props} />
      <Outputs {...props} />
    </div>
  );
}
