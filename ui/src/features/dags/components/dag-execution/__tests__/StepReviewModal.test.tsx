// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen } from '@testing-library/react';
import type { ComponentProps, ComponentType, ReactNode } from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { components } from '@/api/v1/schema';
import { UserPreferencesProvider } from '@/contexts/UserPreference';
import { I18nProvider } from '@/i18n/I18nProvider';
import { preloadStaticCatalogs } from '@/test/catalogs';
import { StepReviewModal } from '../StepReviewModal';

type Approval = components['schemas']['ApprovalConfig'];

preloadStaticCatalogs();

function renderModal(
  approval: Approval,
  action: Pick<
    ComponentProps<typeof StepReviewModal>,
    'onApprove' | 'onPushBack'
  >,
  wrapper?: ComponentType<{ children: ReactNode }>
) {
  render(
    <StepReviewModal
      visible
      dismissModal={vi.fn()}
      step={{ name: 'review', approval }}
      {...action}
    />,
    { wrapper }
  );
}

describe('StepReviewModal', () => {
  afterEach(() => {
    localStorage.clear();
  });

  // Safari reports the Enter that ends a composition with keyCode 229 and
  // isComposing false.
  it.each([{ isComposing: true }, { keyCode: 229 }])(
    'does not submit on an Enter of an input method: %o',
    async (composition) => {
      const onApprove = vi.fn().mockResolvedValue(undefined);
      renderModal({ input: ['reason'], required: ['reason'] }, { onApprove });
      const field = screen.getByLabelText(/reason/);
      fireEvent.change(field, { target: { value: '確認済み' } });

      fireEvent.keyDown(field, { key: 'Enter', ...composition });
      expect(onApprove).not.toHaveBeenCalled();

      fireEvent.keyDown(field, { key: 'Enter' });
      expect(onApprove).toHaveBeenCalledExactlyOnceWith({ reason: '確認済み' });
      expect(
        await screen.findByRole('button', { name: 'Approve' })
      ).toBeEnabled();
    }
  );

  it('says what a retry does', () => {
    renderModal({}, { onPushBack: vi.fn() });

    expect(screen.getByRole('dialog')).toHaveAccessibleDescription(
      'Runs this step again, then waits for approval again.'
    );
  });

  it('names the step that a retry starts from', () => {
    renderModal({ rewindTo: 'draft' }, { onPushBack: vi.fn() });

    expect(screen.getByRole('dialog')).toHaveAccessibleDescription(
      'Runs draft and every step that depends on it again, then waits for approval again.'
    );
  });

  it('follows the language of the user', () => {
    localStorage.setItem(
      'user_preferences',
      JSON.stringify({ locale: 'ja', localeChosen: true })
    );
    renderModal(
      { input: ['reason'], rewindTo: 'draft' },
      { onPushBack: vi.fn() },
      ({ children }) => (
        <UserPreferencesProvider>
          <I18nProvider>{children}</I18nProvider>
        </UserPreferencesProvider>
      )
    );

    expect(
      screen.getByRole('dialog', { name: '再試行: review' })
    ).toHaveAccessibleDescription(/draft/);
    expect(screen.getByRole('button', { name: '再試行' })).toBeVisible();
    expect(screen.getByPlaceholderText('reason を入力')).toBeVisible();
  });
});
