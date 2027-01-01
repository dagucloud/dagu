// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { ReactElement } from 'react';
import type { WaitDefaults } from '../../contracts';
import type { SectionProps } from '../types';
import { ContinueOn } from './flow/ContinueOn';
import { Dependencies } from './flow/Dependencies';
import { EnvEditor } from './flow/EnvEditor';
import { FailOn } from './flow/FailOn';
import { Outputs } from './flow/Outputs';
import { Preconditions } from './flow/Preconditions';
import { Timing } from './flow/Timing';
import { WaitFor } from './flow/WaitFor';

/**
 * Flow settings of a step: dependencies (read-only), the wait before each
 * attempt, timeout and retry, `continue_on`, `fail_on`, preconditions,
 * environment and declared outputs. `docText` is the text of the DAG, whose
 * YAML nodes tell what the form can edit.
 */
export function FlowSection(
  props: SectionProps & { docText?: string; waitDefaults?: WaitDefaults }
): ReactElement {
  return (
    <div className="space-y-3">
      <Dependencies {...props} />
      <WaitFor {...props} />
      <Timing {...props} />
      <ContinueOn {...props} />
      <FailOn {...props} />
      <Preconditions {...props} />
      <EnvEditor {...props} />
      <Outputs {...props} />
    </div>
  );
}
