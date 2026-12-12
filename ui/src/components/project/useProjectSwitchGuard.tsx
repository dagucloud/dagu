// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { ConfirmDialog } from '@/components/ui/confirm-dialog';
import { useLeaveGuardHost } from '@/contexts/LeaveGuardHostContext';
import { useI18n } from '@/i18n/I18nProvider';

/**
 * Asks before a project switch, which takes the page away, drops the edits
 * of a page while unsaved is true. Returns the question to render.
 */
export function useProjectSwitchGuard(unsaved: boolean): React.ReactNode {
  const { ts } = useI18n();
  const register = useLeaveGuardHost()?.register;
  const [leave, setLeave] = React.useState<(() => void) | null>(null);

  React.useEffect(() => {
    if (!unsaved || !register) return;
    return register((next) => setLeave(() => next));
  }, [register, unsaved]);

  const confirm = () => {
    setLeave(null);
    leave?.();
  };

  return (
    <ConfirmDialog
      title={ts('Leave without saving?')}
      buttonText={ts('Leave')}
      visible={leave !== null}
      dismissModal={() => setLeave(null)}
      onSubmit={confirm}
      initialFocus="cancel"
      restoreFocus
    >
      {ts('The changes in this section are not saved. Leave and discard them?')}
    </ConfirmDialog>
  );
}
